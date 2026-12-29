/*
Copyright 2022 The KubeEdge Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package session

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/reliablesyncs/v1alpha1"
	reliableclient "github.com/kubeedge/api/client/clientset/versioned"
	beehivemodel "github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/messagelayer"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/modules"
	deviceconst "github.com/kubeedge/kubeedge/cloud/pkg/devicecontroller/constants"
	edgeconst "github.com/kubeedge/kubeedge/cloud/pkg/edgecontroller/constants"
	"github.com/kubeedge/kubeedge/cloud/pkg/synccontroller"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
	"github.com/kubeedge/kubeedge/pkg/metaserver/util"
	"github.com/kubeedge/kubeedge/pkg/viaduct/pkg/conn"
)

var sendRetryInterval = 5 * time.Second

// session termination error type
const (
	NoErr = iota
	TransportErr
	NodeStopErr
	QueueShutdownErr
)

// ErrWaitTimeout is returned when the condition exited without success.
var ErrWaitTimeout = errors.New("timed out waiting for the condition")

// errDeleteNotRecorded is returned when the edge acknowledged a delete, but the ObjectSync or
// ClusterObjectSync of the object could not be deleted.
var errDeleteNotRecorded = errors.New("acknowledged delete is not recorded")

// NodeSession is an abstraction of a node connection lifecycle.
type NodeSession struct {
	// nodeID is the identifier of the edge node and is unique in the cluster
	nodeID string

	// projectID is the project ID to which the edge node belongs
	projectID string

	// connection is the underlying net connection (websocket or QUIC)
	connection conn.Connection

	// keepaliveInterval is the interval in seconds that keepalive messages
	// are received from the peer.
	keepaliveInterval time.Duration

	// keepaliveChan defines a chan which will receive the keepalive message
	keepaliveChan chan struct{}

	// nodeMessagePool stores all the message that will send to an single edge node
	nodeMessagePool *common.NodeMessagePool

	// ackMessageCache records the mapping of message ID to its response channel
	ackMessageCache sync.Map

	// reliableClient the objectSync client for interacting with Kubernetes API servers
	reliableClient reliableclient.Interface

	// terminateErr records the error type of session termination
	terminateErr int32

	// stopOnce is used to mark that session Terminating can only be executed once
	stopOnce sync.Once

	ctx        context.Context
	cancelFunc context.CancelFunc
}

func NewNodeSession(
	nodeID, projectID string,
	connection conn.Connection,
	keepaliveInterval time.Duration,
	nodeMessagePool *common.NodeMessagePool,
	reliableClient reliableclient.Interface,
) *NodeSession {
	ctx, cancelFunc := context.WithCancel(context.Background())
	return &NodeSession{
		ctx:               ctx,
		cancelFunc:        cancelFunc,
		nodeID:            nodeID,
		projectID:         projectID,
		connection:        connection,
		keepaliveInterval: keepaliveInterval,
		keepaliveChan:     make(chan struct{}, 1),
		nodeMessagePool:   nodeMessagePool,
		reliableClient:    reliableClient,
		terminateErr:      NoErr,
	}
}

// KeepAliveMessage receive keepalive message from edge node
func (ns *NodeSession) KeepAliveMessage() {
	select {
	case ns.keepaliveChan <- struct{}{}:
	default:
		klog.Warningf("keepaliveChan is full for %s", ns.nodeID)
	}
}

// ReceiveMessageAck receive the message ack from edge node
func (ns *NodeSession) ReceiveMessageAck(parentID string) {
	// LoadAndDelete is atomic, so that only one caller can obtain the ack channel
	// and close it. The same message is resent several times by sendMessageWithRetry,
	// hence duplicated acks carrying the same parentID are expected, and they may be
	// handled concurrently. A separate Load and Delete would let two of them close
	// the same channel and panic.
	ackChan, exist := ns.ackMessageCache.LoadAndDelete(parentID)
	if exist {
		close(ackChan.(chan struct{}))
	}
}

// Start the main goroutine responsible for serving node session
func (ns *NodeSession) Start() {
	klog.Infof("Start session for edge node %s", ns.nodeID)

	go ns.KeepAliveCheck()
	go ns.SendAckMessage()
	go ns.SendNoAckMessage()

	<-ns.ctx.Done()
}

// KeepAliveCheck
// A goroutine running KeepAliveCheck is started for each connection.
func (ns *NodeSession) KeepAliveCheck() {
	keepaliveTimer := time.NewTimer(ns.keepaliveInterval)

	for {
		// timer may be not active, and fired
		if !keepaliveTimer.Stop() {
			select {
			case <-keepaliveTimer.C:
			default:
			}
		}

		keepaliveTimer.Reset(ns.keepaliveInterval)

		select {
		case <-ns.ctx.Done():
			return

		case _, ok := <-ns.keepaliveChan:
			if !ok {
				klog.Errorf("Stop keepalive check for node: %s", ns.nodeID)
				return
			}
			klog.V(4).Infof("Node %s is still alive", ns.nodeID)

		case <-keepaliveTimer.C:
			klog.Errorf("timeout to receive keepalive for node %s", ns.nodeID)

			ns.SetTerminateErr(TransportErr)

			// Terminating node session
			ns.Terminating()
		}
	}
}

// SendAckMessage loops forever sending message that require acknowledgment
// to the edge node until an error is encountered (or the connection is closed).
func (ns *NodeSession) SendAckMessage() {
	for {
		select {
		case <-ns.ctx.Done():
			return

		default:
			exit, err := ns.syncAckMessage()
			if err != nil {
				klog.Errorf("syncAckMessage err: %v", err)
			}

			if exit {
				ns.Terminating()

				// exit loop
				return
			}
		}
	}
}

// SendNoAckMessage loops forever sending the message that does not require acknowledgment
// to the edge node until an error is encountered (or the connection is closed).
func (ns *NodeSession) SendNoAckMessage() {
	for {
		select {
		case <-ns.ctx.Done():
			return

		default:
			exit, err := ns.syncNoAckMessage()
			if err != nil {
				klog.Errorf("syncNoAckMessage err: %v", err)
			}

			if exit {
				ns.Terminating()

				// exit loop
				return
			}
		}
	}
}

// Terminating terminates the node session and it is called when the client goes offline,
// It will shutdown the message queue and the goroutine associated with it will exit.
func (ns *NodeSession) Terminating() {
	ns.stopOnce.Do(func() {
		ns.cancelFunc()

		ns.nodeMessagePool.ShutDown()

		// ignore close error
		_ = ns.connection.Close()
	})
}

func (ns *NodeSession) SetTerminateErr(terminateErr int32) {
	if atomic.LoadInt32(&ns.terminateErr) != NoErr {
		return
	}

	atomic.StoreInt32(&ns.terminateErr, terminateErr)
}

func (ns *NodeSession) GetTerminateErr() int32 {
	return atomic.LoadInt32(&ns.terminateErr)
}

func (ns *NodeSession) syncNoAckMessage() (bool, error) {
	key, quit := ns.nodeMessagePool.NoAckMessageQueue.Get()
	if quit {
		ns.SetTerminateErr(QueueShutdownErr)
		return true, fmt.Errorf("NoAckMessageQueue for node %s has shutdown", ns.nodeID)
	}

	defer func() {
		// NoAckMessage will be deleted no matter send success or failure
		ns.nodeMessagePool.NoAckMessageQueue.Forget(key)
		// You must call Done with item when you have finished processing it.
		ns.nodeMessagePool.NoAckMessageQueue.Done(key)
	}()

	msg, err := ns.nodeMessagePool.GetNoAckMessage(key.(string))
	if err != nil {
		return false, err
	}

	defer func() {
		// delete message from the store
		if err := ns.nodeMessagePool.NoAckMessageStore.Delete(msg); err != nil {
			klog.Errorf("failed to delete message from store, err: %v", err)
		}
	}()

	if model.IsNodeStopped(msg) {
		ns.SetTerminateErr(NodeStopErr)
		klog.Warningf("node %s is deleted, message for node will be cleaned up", ns.nodeID)
		return true, nil
	}

	klog.V(4).Infof("send message to node %s, %s, content %s", ns.nodeID, msg.String(), msg.Content)

	common.TrimMessage(msg)

	if err := ns.connection.WriteMessageAsync(msg); err != nil {
		ns.SetTerminateErr(TransportErr)
		return true, fmt.Errorf("send message to edge node %s err: %v", ns.nodeID, err)
	}

	return false, nil
}

func (ns *NodeSession) syncAckMessage() (bool, error) {
	key, quit := ns.nodeMessagePool.AckMessageQueue.Get()
	if quit {
		ns.SetTerminateErr(QueueShutdownErr)
		return true, fmt.Errorf("AckMessageQueue for node %s has shutdown", ns.nodeID)
	}
	defer ns.nodeMessagePool.AckMessageQueue.Done(key)

	msg, err := ns.nodeMessagePool.GetAckMessage(key.(string))
	if err != nil {
		return false, err
	}

	klog.V(4).Infof("send message to node %s, %s, content %s", ns.nodeID, msg.String(), msg.Content)

	copyMsg := common.DeepCopy(msg)
	common.TrimMessage(copyMsg)

	err = ns.sendMessageWithRetry(copyMsg, msg)
	switch {
	case err == nil:
		// no err, forget this key and return
		ns.nodeMessagePool.AckMessageQueue.Forget(key)
		return false, nil

	case errors.Is(err, errDeleteNotRecorded):
		// the object is gone from the edge, but its record stays: send the delete again later
		ns.nodeMessagePool.AckMessageQueue.AddRateLimited(key)
		return false, err

	case err == ErrWaitTimeout:
		// if err is timeout err, we will add the message to queue again
		ns.nodeMessagePool.AckMessageQueue.AddRateLimited(key)
		return false, fmt.Errorf("send message to node %s err: %v, message: %s", ns.nodeID, err, msg.String())

	default:
		ns.SetTerminateErr(TransportErr)
		// if err is Transport Error, we will terminating node session
		return true, err
	}
}

func (ns *NodeSession) sendMessageWithRetry(copyMsg, msg *beehivemodel.Message) error {
	ackChan := make(chan struct{})
	ns.ackMessageCache.Store(copyMsg.GetID(), ackChan)

	// initialize retry count and timer for sending message
	retryCount := 0
	ticker := time.NewTimer(sendRetryInterval)

	err := ns.connection.WriteMessageAsync(copyMsg)
	if err != nil {
		return err
	}

	for {
		select {
		case <-ackChan:
			return ns.saveSuccessPoint(msg)

		case <-ticker.C:
			if retryCount == 4 {
				return ErrWaitTimeout
			}

			err := ns.connection.WriteMessageAsync(copyMsg)
			if err != nil {
				return err
			}

			retryCount++
			ticker.Reset(sendRetryInterval)
		}
	}
}

// saveSuccessPoint records what the edge acknowledged. It fails only for a delete that must be
// sent again; a failed update leaves the record behind, and the sync loop sends the object again.
func (ns *NodeSession) saveSuccessPoint(msg *beehivemodel.Message) error {
	switch {
	case msg.GetGroup() == deviceconst.GroupTwin:
		// TODO: save device info
		return nil

	case msg.GetGroup() == edgeconst.GroupResource && msg.GetOperation() == beehivemodel.DeleteOperation:
		if err := ns.saveDeleteSuccess(msg); err != nil {
			return err
		}

	case msg.GetGroup() == edgeconst.GroupResource:
		resourceNamespace, _ := messagelayer.GetNamespace(*msg)
		if resourceNamespace == models.NullNamespace {
			ns.saveNonNamespaceResourceSuccess(msg)
		} else {
			ns.saveNamespaceResourceSuccess(msg)
		}
	}

	klog.V(4).Infof("saveSuccessPoint successfully for message: %s", msg.GetResource())
	return nil
}

func (ns *NodeSession) saveDeleteSuccess(msg *beehivemodel.Message) error {
	resourceNamespace, _ := messagelayer.GetNamespace(*msg)
	resourceUID, err := common.GetMessageUID(*msg)
	if err != nil {
		klog.Errorf("failed to get message UID %v, err: %v", msg, err)
		return nil
	}
	return ns.deleteSuccessPoint(resourceNamespace, synccontroller.BuildObjectSyncName(ns.nodeID, resourceUID), msg)
}

func (ns *NodeSession) saveNamespaceResourceSuccess(msg *beehivemodel.Message) {
	resourceNamespace, _ := messagelayer.GetNamespace(*msg)
	resourceName, _ := messagelayer.GetResourceName(*msg)
	resourceType, _ := messagelayer.GetResourceType(*msg)

	resourceUID, err := common.GetMessageUID(*msg)
	if err != nil {
		klog.Errorf("failed to get message UID %v, err: %v", msg, err)
		return
	}

	objectSyncName := synccontroller.BuildObjectSyncName(ns.nodeID, resourceUID)

	objectSync, err := ns.reliableClient.
		ReliablesyncsV1alpha1().
		ObjectSyncs(resourceNamespace).
		Get(context.Background(), objectSyncName, metav1.GetOptions{})

	switch {
	case err == nil:

	case apierrors.IsNotFound(err):
		// create objectSync if not found
		objectSync = &v1alpha1.ObjectSync{
			ObjectMeta: metav1.ObjectMeta{
				Name:      objectSyncName,
				Namespace: resourceNamespace,
			},
			Spec: v1alpha1.ObjectSyncSpec{
				ObjectAPIVersion: util.GetMessageAPIVersion(msg),
				ObjectKind:       util.GetMessageResourceType(msg),
				ObjectName:       resourceName,
			},
		}

		if objectSync.Spec.ObjectKind == "" {
			klog.ErrorS(nil, "failed to init objectSync, ObjectKind is empty",
				"objectSyncName", objectSyncName,
				"resourceType", resourceType,
				"resourceNamespace", resourceNamespace,
				"resourceName", resourceName,
				"message", msg.GetContent())
			return
		}

		objectSync, err = ns.reliableClient.
			ReliablesyncsV1alpha1().
			ObjectSyncs(resourceNamespace).
			Create(context.Background(), objectSync, metav1.CreateOptions{})
		if err != nil {
			klog.Errorf("Failed to create objectSync: %s, err: %v", objectSyncName, err)
			return
		}

	default:
		// request objectSync from KubeAPIServer err
		klog.Errorf("Failed to get objectSync: %s, err: %v", objectSyncName, err)
		return
	}

	objectSync.Status.ObjectResourceVersion = msg.GetResourceVersion()
	_, err = ns.reliableClient.
		ReliablesyncsV1alpha1().
		ObjectSyncs(resourceNamespace).
		UpdateStatus(context.Background(), objectSync, metav1.UpdateOptions{})

	if err != nil {
		klog.ErrorS(err, "failed to update objectSync",
			"objectSyncName", objectSyncName,
			"resourceType", resourceType,
			"resourceNamespace", resourceNamespace,
			"resourceName", resourceName)
		return
	}
}

func (ns *NodeSession) saveNonNamespaceResourceSuccess(msg *beehivemodel.Message) {
	resourceName, _ := messagelayer.GetResourceName(*msg)
	resourceType, _ := messagelayer.GetResourceType(*msg)

	resourceUID, err := common.GetMessageUID(*msg)
	if err != nil {
		klog.Errorf("failed to get message UID %v, err: %v", msg, err)
		return
	}

	clusterObjectSyncName := synccontroller.BuildObjectSyncName(ns.nodeID, resourceUID)

	clusterObjectSync, err := ns.reliableClient.
		ReliablesyncsV1alpha1().ClusterObjectSyncs().
		Get(context.Background(), clusterObjectSyncName, metav1.GetOptions{})

	switch {
	case err == nil:

	case apierrors.IsNotFound(err):
		// create clusterObjectSync if not found
		clusterObjectSync = &v1alpha1.ClusterObjectSync{
			ObjectMeta: metav1.ObjectMeta{
				Name: clusterObjectSyncName,
			},
			Spec: v1alpha1.ObjectSyncSpec{
				ObjectAPIVersion: util.GetMessageAPIVersion(msg),
				ObjectKind:       util.GetMessageResourceType(msg),
				ObjectName:       resourceName,
			},
		}

		if clusterObjectSync.Spec.ObjectKind == "" {
			klog.ErrorS(nil, "failed to init objectSync, ObjectKind is empty",
				"objectSyncName", clusterObjectSyncName,
				"resourceType", resourceType,
				"resourceName", resourceName,
				"message", msg.GetContent())
			return
		}

		clusterObjectSync, err = ns.reliableClient.
			ReliablesyncsV1alpha1().ClusterObjectSyncs().
			Create(context.Background(), clusterObjectSync, metav1.CreateOptions{})
		if err != nil {
			klog.Errorf("Failed to create clusterObjectSync: %s, err: %v", clusterObjectSyncName, err)
			return
		}

	default:
		// request clusterObjectSync from KubeAPIServer err
		klog.Errorf("Failed to get clusterObjectSync: %s, err: %v", clusterObjectSyncName, err)
		return
	}

	clusterObjectSync.Status.ObjectResourceVersion = msg.GetResourceVersion()
	_, err = ns.reliableClient.
		ReliablesyncsV1alpha1().ClusterObjectSyncs().
		UpdateStatus(context.Background(), clusterObjectSync, metav1.UpdateOptions{})

	if err != nil {
		klog.ErrorS(err, "failed to update clusterObjectSync",
			"objectSyncName", clusterObjectSyncName,
			"resourceType", resourceType,
			"resourceName", resourceName)
		return
	}
}

// deleteSuccessPoint removes the record of an object that the edge deleted. While the record
// stays, an update with the same resourceVersion is dropped, so a failure keeps the delete of
// a policy object until the session ends.
func (ns *NodeSession) deleteSuccessPoint(resourceNamespace, objectSyncName string, msg *beehivemodel.Message) error {
	var err error
	if resourceNamespace == models.NullNamespace {
		err = ns.reliableClient.
			ReliablesyncsV1alpha1().ClusterObjectSyncs().
			Delete(context.Background(), objectSyncName, *metav1.NewDeleteOptions(0))
	} else {
		err = ns.reliableClient.
			ReliablesyncsV1alpha1().
			ObjectSyncs(resourceNamespace).
			Delete(context.Background(), objectSyncName, *metav1.NewDeleteOptions(0))
	}
	if err != nil && !apierrors.IsNotFound(err) {
		// Other sources do not add an object back at the same resourceVersion, and a pod delete
		// sent again could remove a new pod with the same name.
		if msg.GetSource() != modules.PolicyControllerModuleName {
			klog.Errorf("failed to delete sync record %s/%s: %v", resourceNamespace, objectSyncName, err)
			ns.removeAckedDelete(msg)
			return nil
		}
		ns.keepAckedDelete(msg)
		return fmt.Errorf("%w: %s/%s: %v", errDeleteNotRecorded, resourceNamespace, objectSyncName, err)
	}

	ns.removeAckedDelete(msg)
	return nil
}

// keepAckedDelete makes the store hold what to send after the acknowledged delete msg could not
// be recorded: an add-back that replaced it, or else msg itself again.
func (ns *NodeSession) keepAckedDelete(msg *beehivemodel.Message) {
	pool := ns.nodeMessagePool
	pool.AckMessageLock.Lock()
	defer pool.AckMessageLock.Unlock()

	item, exist, err := pool.AckMessageStore.Get(msg)
	if err == nil && exist && common.KeepAfterDeleteAck(item.(*beehivemodel.Message), msg) {
		return
	}
	if err := pool.AckMessageStore.Add(msg); err != nil {
		klog.Errorf("failed to keep message %s, err: %v", msg.GetID(), err)
	}
}

// removeAckedDelete removes the acknowledged delete msg from the store. A message that replaced
// it is kept only if it adds the object back (common.KeepAfterDeleteAck); anything else is
// dropped, see TestNodeSessionAckDropsReplacingMessage.
func (ns *NodeSession) removeAckedDelete(msg *beehivemodel.Message) {
	pool := ns.nodeMessagePool
	pool.AckMessageLock.Lock()
	defer pool.AckMessageLock.Unlock()

	item, exist, err := pool.AckMessageStore.Get(msg)
	if err != nil || !exist {
		return
	}
	stored := item.(*beehivemodel.Message)
	if stored.GetID() != msg.GetID() {
		if common.KeepAfterDeleteAck(stored, msg) {
			klog.Infof("keep message %s %s %s (resourceVersion %s) for node %s after acknowledged delete %s",
				stored.GetID(), stored.GetOperation(), stored.GetResource(), stored.GetResourceVersion(), ns.nodeID, msg.GetID())
			return
		}
		common.DroppedBehindDeleteLogf(stored)("drop message %s %s %s from %s (resourceVersion %q) for node %s: it replaced delete %s, which is acknowledged",
			stored.GetID(), stored.GetOperation(), stored.GetResource(), stored.GetSource(), stored.GetResourceVersion(), ns.nodeID, msg.GetID())
	}
	if err := pool.AckMessageStore.Delete(stored); err != nil {
		klog.Errorf("failed to delete message %v, err: %v", stored, err)
	}
}
