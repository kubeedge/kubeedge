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

package dispatcher

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/reliablesyncs/v1alpha1"
	reliableclient "github.com/kubeedge/api/client/clientset/versioned"
	synclisters "github.com/kubeedge/api/client/listers/reliablesyncs/v1alpha1"
	beehivecontext "github.com/kubeedge/beehive/pkg/core/context"
	beehivemodel "github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/session"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/client"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/messagelayer"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/modules"
	"github.com/kubeedge/kubeedge/cloud/pkg/synccontroller"
	taskutil "github.com/kubeedge/kubeedge/cloud/pkg/taskmanager/v1alpha1/util"
	commonconst "github.com/kubeedge/kubeedge/common/constants"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
	"github.com/kubeedge/kubeedge/pkg/metaserver"
	"github.com/kubeedge/kubeedge/pkg/metaserver/util"
	taskmsg "github.com/kubeedge/kubeedge/pkg/nodetask/message"
)

// There are two `AcknowledgeMode` for message that send to edge node
// ------------------------------------------------------------------
// ACK mode: In this mode, the edge node MUST send acknowledgement to
// the CloudHub for the messages it receive after successfully process.
// After metaManger successfully stores the message in the edge node,
// an acknowledgement will be sent to the CloudHub to inform that the
// message was successfully processed. If the connection lost before edge
// node sends acknowledgement for the message, the server will assume the
// message has not been processed successfully and will resend the message
// to the edge node until CloudHub receive the acknowledgement message.
// ------------------------------------------------------------------
// NO-ACK mode: In this mode, edge node does not send acknowledgement
// to the CloudHub for the messages it receives. The CloudHub will
// assume the edge node has received the message and is successfully
// processed. This acknowledgment mode can cause messages being transmitted
// to the edge node to get dropped. But this mode usually is used when
// send response message for request from the edge, so if the edge node
// do not receive the message, it will issue a new request and try again.
// ------------------------------------------------------------------

// MessageDispatcher is responsible for the dispatch of upstream messages
// (edge to cloud) and downstream messages (cloud to edge)
type MessageDispatcher interface {
	// DispatchDownstream continuously reads the messages from cloudHub module,
	// and according to the content of the message, the message is dispatched
	// to the message queue of each edge node.
	DispatchDownstream()

	// DispatchUpstream dispatch messages sent from edge nodes to the cloud,
	// such as node status messages, pod status messages, etc.
	DispatchUpstream(message *beehivemodel.Message, info *model.HubInfo)

	// AddNodeMessagePool add the given node message pool to the dispatcher.
	AddNodeMessagePool(nodeID string, pool *common.NodeMessagePool)

	// DeleteNodeMessagePool deletes the given node message pool from the dispatcher.
	DeleteNodeMessagePool(nodeID string, pool *common.NodeMessagePool)

	// GetNodeMessagePool provides the nodeMessagePool that matches node ID
	GetNodeMessagePool(nodeID string) *common.NodeMessagePool

	// Publish sends the given message to module according to the message source
	Publish(msg *beehivemodel.Message) error
}

type messageDispatcher struct {
	// NodeMessagePools stores and manages access to nodeMessagePool, maintaining
	// the mappings between nodeID and its nodeMessagePool.
	NodeMessagePools sync.Map

	// SessionManager
	SessionManager *session.Manager

	// objectSync client for interacting with Kubernetes API servers.
	reliableClient reliableclient.Interface

	// objectSyncLister can list/get objectSync from the shared informer's store
	objectSyncLister synclisters.ObjectSyncLister

	// clusterObjectSyncLister can list/get clusterObjectSync from the shared informer's store
	clusterObjectSyncLister synclisters.ClusterObjectSyncLister

	// syncRecordQueue holds the objectSyncs and clusterObjectSyncs to create
	// for resources sent to an edge node for the first time.
	syncRecordQueue workqueue.TypedRateLimitingInterface[syncRecord]
}

// NewMessageDispatcher initializes a new MessageDispatcher
func NewMessageDispatcher(
	sessionManager *session.Manager,
	objectSyncLister synclisters.ObjectSyncLister,
	clusterObjectSyncLister synclisters.ClusterObjectSyncLister,
	reliableClient reliableclient.Interface) MessageDispatcher {
	return &messageDispatcher{
		objectSyncLister:        objectSyncLister,
		clusterObjectSyncLister: clusterObjectSyncLister,
		reliableClient:          reliableClient,
		SessionManager:          sessionManager,
		syncRecordQueue:         newSyncRecordQueue(defaultSyncRecordRateLimiter()),
	}
}

func (md *messageDispatcher) DispatchDownstream() {
	go md.runSyncRecordWorkers(beehivecontext.Done())

	for {
		select {
		case <-beehivecontext.Done():
			klog.Warning("DispatchDownstream loop stopped")
			return

		default:
			msg, err := beehivecontext.Receive(modules.CloudHubModuleName)
			if err != nil {
				klog.Errorf("receive message failed %v", err)
				continue
			}

			klog.V(4).Infof("[DispatchDownstream] dispatch Message to edge: %+v", msg)

			nodeID, err := GetNodeID(&msg)
			if nodeID == "" || err != nil {
				klog.Warningf("node id is not found in the message: %+v", msg)
				continue
			}

			if !model.IsToEdge(&msg) {
				klog.Warningf("skip message not to edge node %s: %+v", nodeID, msg)
				continue
			}

			switch {
			case noAckRequired(&msg):
				md.enqueueNoAckMessage(nodeID, &msg)
			default:
				md.enqueueAckMessage(nodeID, &msg)
			}
		}
	}
}

func (md *messageDispatcher) DispatchUpstream(message *beehivemodel.Message, info *model.HubInfo) {
	switch {
	case message.GetOperation() == model.OpKeepalive:
		klog.V(4).Infof("Keepalive message received from node: %s", info.NodeID)

		err := md.SessionManager.KeepAliveMessage(info.NodeID)
		if err != nil {
			klog.Errorf("node %s receive keep alive message err: %v", info.NodeID, err)
		}

	case common.IsVolumeResource(message.GetResource()):
		beehivecontext.SendResp(*message)

	case message.GetOperation() == beehivemodel.ResponseOperation:
		err := md.SessionManager.ReceiveMessageAck(info.NodeID, message.Header.ParentID)
		if err != nil {
			klog.Errorf("node %s receive message ack err: %v", info.NodeID, err)
		}

	case message.GetOperation() == beehivemodel.ResponseErrorOperation:
		klog.Errorf("node %s receive message %s error response: %v", info.NodeID, message.GetID(), message.GetContent())

	case message.GetOperation() == beehivemodel.UploadOperation && message.GetGroup() == modules.UserGroup:
		message.Router.Resource = fmt.Sprintf("node/%s/%s", info.NodeID, message.Router.Resource)
		beehivecontext.Send(modules.RouterModuleName, *message)

	case message.GetOperation() == taskutil.TaskPrePull ||
		message.GetOperation() == taskutil.TaskUpgrade ||
		message.GetOperation() == taskmsg.OperationUpdateNodeActionStatus:
		beehivecontext.SendToGroup(modules.TaskManagerModuleGroup, *message)

	case message.GetResource() == beehivemodel.ResourceTypeK8sCA:
		respMsg := beehivemodel.NewMessage(message.GetID()).FillBody(string(client.GetK8sCA())).
			BuildRouter(modules.CloudHubModuleName, "resource", fmt.Sprintf("node/%s/%s", info.NodeID, message.GetResource()), beehivemodel.ResponseOperation)
		beehivecontext.Send(modules.CloudHubModuleName, *respMsg)

	default:
		err := md.PubToController(info, message)
		if err != nil {
			// content is not logged since it may contain sensitive information
			klog.Errorf("Failed PubToController nodeID %s, message: %s, error: %v", info.NodeID, message.String(), err)
		}
	}
}

func (md *messageDispatcher) PubToController(info *model.HubInfo, msg *beehivemodel.Message) error {
	msg.SetResourceOperation(fmt.Sprintf("node/%s/%s", info.NodeID, msg.GetResource()), msg.GetOperation())
	if model.IsFromEdge(msg) {
		return md.Publish(msg)
	}
	return nil
}

func (md *messageDispatcher) enqueueNoAckMessage(nodeID string, msg *beehivemodel.Message) {
	nodeMessagePool := md.GetNodeMessagePool(nodeID)

	messageKey, err := common.NoAckMessageKeyFunc(msg)
	if err != nil {
		klog.Errorf("failed to get key for no-ack message, err: %v", err)
		return
	}
	if err := nodeMessagePool.NoAckMessageStore.Add(msg); err != nil {
		klog.Errorf("failed to add message %v to NoAckMessageStore, err: %v", msg, err)
		return
	}
	nodeMessagePool.NoAckMessageQueue.Add(messageKey)
}

func (md *messageDispatcher) enqueueAckMessage(nodeID string, msg *beehivemodel.Message) {
	// Message that require ack MUST have resource version.
	if msg.GetResourceVersion() == "" && !isDeleteMessage(msg) {
		return
	}

	nodeMessagePool := md.GetNodeMessagePool(nodeID)
	nodeQueue := nodeMessagePool.AckMessageQueue
	nodeStore := nodeMessagePool.AckMessageStore

	messageKey, err := common.AckMessageKeyFunc(msg)
	if err != nil {
		klog.Errorf("fail to get key for message: %s, err: %v", msg.String(), err)
		return
	}

	shouldEnqueue := false
	defer func() {
		if shouldEnqueue {
			if err := nodeStore.Add(msg); err != nil {
				klog.Errorf("fail to add message %v nodeStore, err: %v", msg, err)
				return
			}
			nodeQueue.Add(messageKey)
		}
	}()

	// If the message operation is delete, force to sync the resource message
	// If the message operation is response, force to sync the resource message,
	// since the edgeCore requests it.
	if isDeleteMessage(msg) || msg.GetOperation() == beehivemodel.ResponseOperation {
		shouldEnqueue = true
		return
	}

	item, exist, _ := nodeStore.GetByKey(messageKey)
	if exist {
		msgInStore := item.(*beehivemodel.Message)
		if isDeleteMessage(msgInStore) ||
			synccontroller.CompareResourceVersion(msg.GetResourceVersion(), msgInStore.GetResourceVersion()) <= 0 {
			// If the message resource version is older than the message in store or the operation
			// for the message in store is delete, The message will be discarded directly.
			return
		}
		shouldEnqueue = true
		return
	}

	// If the message doesn't exist in the store, then compare it with
	// the version stored in the objectSync or clusterObjectSync.
	resourceNamespace, _ := messagelayer.GetNamespace(*msg)
	if resourceNamespace == models.NullNamespace {
		shouldEnqueue = md.enqueueNonNamespacedResource(nodeID, msg)
	} else {
		shouldEnqueue = md.enqueueNamespacedResource(nodeID, msg)
	}
}

func (md *messageDispatcher) enqueueNonNamespacedResource(nodeID string, msg *beehivemodel.Message) bool {
	resourceUID, err := common.GetMessageUID(*msg)
	if err != nil {
		klog.Errorf("fail to get message UID for message: %s", msg.Header.ID)
		return false
	}

	clusterObjectSyncName := synccontroller.BuildObjectSyncName(nodeID, resourceUID)
	clusterObjectSync, err := md.clusterObjectSyncLister.Get(clusterObjectSyncName)

	switch {
	case err == nil && clusterObjectSync.Status.ObjectResourceVersion != "":
		if synccontroller.CompareResourceVersion(msg.GetResourceVersion(), clusterObjectSync.Status.ObjectResourceVersion) > 0 {
			return true
		}

	case err != nil && apierrors.IsNotFound(err):
		// If clusterObjectSync does not exist, this indicates that the message is coming
		// for the first time. The clusterObjectSync is created in the background instead
		// of here, because this loop dispatches the messages of all edge nodes.
		md.syncRecordQueue.Add(newSyncRecord("", clusterObjectSyncName, msg))
		return true

	case err != nil:
		klog.Errorf("failed to get clusterObjectSync %s: %v", clusterObjectSyncName, err)
	}

	return false
}

func (md *messageDispatcher) enqueueNamespacedResource(nodeID string, msg *beehivemodel.Message) bool {
	resourceNamespace, _ := messagelayer.GetNamespace(*msg)
	resourceUID, err := common.GetMessageUID(*msg)
	if err != nil {
		klog.Errorf("fail to get message UID for message: %s", msg.Header.ID)
		return false
	}

	objectSyncName := synccontroller.BuildObjectSyncName(nodeID, resourceUID)
	objectSync, err := md.objectSyncLister.ObjectSyncs(resourceNamespace).Get(objectSyncName)

	switch {
	case err == nil && objectSync.Status.ObjectResourceVersion != "":
		if synccontroller.CompareResourceVersion(msg.GetResourceVersion(), objectSync.Status.ObjectResourceVersion) > 0 {
			return true
		}

	case err != nil && apierrors.IsNotFound(err):
		// If objectSync does not exist, this indicates that the message is coming
		// for the first time. The objectSync is created in the background instead
		// of here, because this loop dispatches the messages of all edge nodes.
		md.syncRecordQueue.Add(newSyncRecord(resourceNamespace, objectSyncName, msg))
		return true

	case err != nil:
		klog.Errorf("failed to get ObjectSync %s/%s: %v", resourceNamespace, objectSyncName, err)
	}

	return false
}

const (
	// syncRecordWorkers is the number of goroutines that initialize sync records.
	syncRecordWorkers = 4

	// maxSyncRecordRetries is the number of retries before a sync record is
	// dropped. The message is queued for the node regardless.
	maxSyncRecordRetries = 8
)

// syncRecord describes the ObjectSync (Namespace is set) or ClusterObjectSync
// (Namespace is empty) to initialize for a resource sent to an edge node for
// the first time. It is comparable, so the workqueue deduplicates it.
type syncRecord struct {
	Namespace  string
	Name       string
	APIVersion string
	Kind       string
	ObjectName string
}

func newSyncRecord(namespace, name string, msg *beehivemodel.Message) syncRecord {
	resourceName, _ := messagelayer.GetResourceName(*msg)
	return syncRecord{
		Namespace:  namespace,
		Name:       name,
		APIVersion: util.GetMessageAPIVersion(msg),
		Kind:       util.GetMessageResourceType(msg),
		ObjectName: resourceName,
	}
}

func (r syncRecord) spec() v1alpha1.ObjectSyncSpec {
	return v1alpha1.ObjectSyncSpec{
		ObjectAPIVersion: r.APIVersion,
		ObjectKind:       r.Kind,
		ObjectName:       r.ObjectName,
	}
}

func newSyncRecordQueue(rateLimiter workqueue.TypedRateLimiter[syncRecord]) workqueue.TypedRateLimitingInterface[syncRecord] {
	return workqueue.NewTypedRateLimitingQueueWithConfig(rateLimiter,
		workqueue.TypedRateLimitingQueueConfig[syncRecord]{Name: "cloudhub-sync-record"})
}

func defaultSyncRecordRateLimiter() workqueue.TypedRateLimiter[syncRecord] {
	return workqueue.NewTypedItemExponentialFailureRateLimiter[syncRecord](500*time.Millisecond, time.Minute)
}

// runSyncRecordWorkers initializes sync records until stopCh is closed.
func (md *messageDispatcher) runSyncRecordWorkers(stopCh <-chan struct{}) {
	for i := 0; i < syncRecordWorkers; i++ {
		go wait.Until(md.syncRecordWorker, time.Second, stopCh)
	}
	<-stopCh
	md.syncRecordQueue.ShutDown()
}

func (md *messageDispatcher) syncRecordWorker() {
	for md.processNextSyncRecord() {
	}
}

func (md *messageDispatcher) processNextSyncRecord() bool {
	record, quit := md.syncRecordQueue.Get()
	if quit {
		return false
	}
	defer md.syncRecordQueue.Done(record)

	err := md.initSyncRecord(record)
	switch {
	case err == nil:
		md.syncRecordQueue.Forget(record)
	case md.syncRecordQueue.NumRequeues(record) < maxSyncRecordRetries:
		klog.ErrorS(err, "Failed to init sync record, will retry",
			"namespace", record.Namespace, "name", record.Name)
		md.syncRecordQueue.AddRateLimited(record)
	default:
		klog.ErrorS(err, "Failed to init sync record, giving up",
			"namespace", record.Namespace, "name", record.Name)
		md.syncRecordQueue.Forget(record)
	}
	return true
}

func (md *messageDispatcher) initSyncRecord(record syncRecord) error {
	if record.Namespace == "" {
		return md.initClusterObjectSync(record)
	}
	return md.initObjectSync(record)
}

// initObjectSync creates the objectSync and sets its resource version to "0",
// so that syncController resends the resource until the edge node ACKs it.
//
// The edge ACK (saveSuccessPoint in NodeSession) may create the objectSync or
// record the acknowledged version at any point concurrently. An existing status
// is never overwritten: it is either "0" already or the version the node has.
func (md *messageDispatcher) initObjectSync(record syncRecord) error {
	cached, err := md.objectSyncLister.ObjectSyncs(record.Namespace).Get(record.Name)
	if err == nil && cached.Status.ObjectResourceVersion != "" {
		return nil
	}

	objectSyncs := md.reliableClient.ReliablesyncsV1alpha1().ObjectSyncs(record.Namespace)
	objectSync, err := objectSyncs.Create(context.Background(), &v1alpha1.ObjectSync{
		ObjectMeta: metav1.ObjectMeta{
			Name:      record.Name,
			Namespace: record.Namespace,
		},
		Spec: record.spec(),
	}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		objectSync, err = objectSyncs.Get(context.Background(), record.Name, metav1.GetOptions{})
	}
	switch {
	case apierrors.IsNotFound(err):
		// The objectSync or its namespace was deleted meanwhile, nothing to track.
		return nil
	case err != nil:
		return err
	case objectSync.Status.ObjectResourceVersion != "":
		return nil
	}

	objectSync.Status.ObjectResourceVersion = "0"
	_, err = objectSyncs.UpdateStatus(context.Background(), objectSync, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	// On conflict the record is retried, and the retry reads the new status.
	return err
}

// initClusterObjectSync is initObjectSync for cluster scoped resources.
func (md *messageDispatcher) initClusterObjectSync(record syncRecord) error {
	cached, err := md.clusterObjectSyncLister.Get(record.Name)
	if err == nil && cached.Status.ObjectResourceVersion != "" {
		return nil
	}

	clusterObjectSyncs := md.reliableClient.ReliablesyncsV1alpha1().ClusterObjectSyncs()
	clusterObjectSync, err := clusterObjectSyncs.Create(context.Background(), &v1alpha1.ClusterObjectSync{
		ObjectMeta: metav1.ObjectMeta{
			Name: record.Name,
		},
		Spec: record.spec(),
	}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		clusterObjectSync, err = clusterObjectSyncs.Get(context.Background(), record.Name, metav1.GetOptions{})
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	case clusterObjectSync.Status.ObjectResourceVersion != "":
		return nil
	}

	clusterObjectSync.Status.ObjectResourceVersion = "0"
	_, err = clusterObjectSyncs.UpdateStatus(context.Background(), clusterObjectSync, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func isDeleteMessage(msg *beehivemodel.Message) bool {
	if msg.GetOperation() == beehivemodel.DeleteOperation {
		return true
	}
	deletionTimestamp, err := common.GetMessageDeletionTimestamp(msg)
	if err != nil {
		klog.Errorf("fail to get message DeletionTimestamp for message: %s", msg.Header.ID)
		return false
	} else if deletionTimestamp != nil {
		return true
	}

	return false
}

// GetNodeID from "beehive/pkg/core/model".Message.Router.Resource
func GetNodeID(msg *beehivemodel.Message) (string, error) {
	resource := msg.Router.Resource
	tokens := strings.Split(resource, commonconst.ResourceSep)
	numOfTokens := len(tokens)
	for i, token := range tokens {
		if token == model.ResNode && i+1 < numOfTokens && tokens[i+1] != "" {
			return tokens[i+1], nil
		}
	}

	return "", fmt.Errorf("no nodeID in Message.Router.Resource: %s", resource)
}

func noAckRequired(msg *beehivemodel.Message) bool {
	msgResource := msg.GetResource()
	switch {
	case strings.Contains(msgResource, beehivemodel.ResourceTypePodlist):
		return true
	case strings.Contains(msgResource, "membership"):
		return true
	case strings.Contains(msgResource, "twin/cloud_updated"):
		return true
	case strings.Contains(msgResource, beehivemodel.ResourceTypeServiceAccountToken):
		return true
	case strings.Contains(msgResource, beehivemodel.ResourceTypeK8sCA):
		return true
	case isVolumeOperation(msg.GetOperation()):
		return true
	case msg.Router.Operation == metaserver.ApplicationResp:
		return true
	case msg.GetGroup() == modules.UserGroup:
		return true
	case msg.GetSource() == modules.TaskManagerModuleName:
		return true
	case msg.GetSource() == modules.NodeUpgradeJobControllerModuleName:
		return true
	case msg.GetOperation() == beehivemodel.ResponseOperation:
		content, ok := msg.Content.(string)
		if ok && content == commonconst.MessageSuccessfulContent {
			return true
		}
		// `error message` is not required to ack
		_, ok = msg.Content.(error)
		if ok {
			return true
		}
		fallthrough
	default:
		if msg.GetSource() == modules.EdgeControllerModuleName {
			resourceType, _ := messagelayer.GetResourceType(*msg)
			if resourceType == beehivemodel.ResourceTypeNode && msg.GetOperation() != beehivemodel.UpdateOperation ||
				resourceType == beehivemodel.ResourceTypeLease ||
				resourceType == beehivemodel.ResourceTypeNodePatch ||
				resourceType == beehivemodel.ResourceTypePodPatch ||
				resourceType == beehivemodel.ResourceTypePodStatus ||
				resourceType == beehivemodel.ResourceTypeCSR ||
				(resourceType == beehivemodel.ResourceTypePod && msg.GetOperation() == beehivemodel.ResponseOperation) {
				return true
			}
		}
	}
	return false
}

func isVolumeOperation(op string) bool {
	return op == commonconst.CSIOperationTypeCreateVolume ||
		op == commonconst.CSIOperationTypeDeleteVolume ||
		op == commonconst.CSIOperationTypeControllerPublishVolume ||
		op == commonconst.CSIOperationTypeControllerUnpublishVolume
}

// GetNodeMessagePool returns the message pool for given node
func (md *messageDispatcher) GetNodeMessagePool(nodeID string) *common.NodeMessagePool {
	nsp, exist := md.NodeMessagePools.Load(nodeID)
	if !exist {
		klog.Warningf("message pool for edge node %s not found and created now", nodeID)
		nodeMessagePool := common.InitNodeMessagePool(nodeID)
		md.NodeMessagePools.Store(nodeID, nodeMessagePool)
		return nodeMessagePool
	}

	return nsp.(*common.NodeMessagePool)
}

func (md *messageDispatcher) AddNodeMessagePool(nodeID string, pool *common.NodeMessagePool) {
	md.NodeMessagePools.Store(nodeID, pool)
}

func (md *messageDispatcher) DeleteNodeMessagePool(nodeID string, pool *common.NodeMessagePool) {
	nsp, exist := md.NodeMessagePools.Load(nodeID)
	if !exist {
		klog.Warningf("message pool not found for node %s", nodeID)
		return
	}

	// This usually happens when the node is disconnect then quickly reconnect
	if nsp.(*common.NodeMessagePool) != pool {
		klog.Warningf("the message pool %s already deleted", nodeID)
		return
	}

	md.NodeMessagePools.Delete(nodeID)
}

func (md *messageDispatcher) Publish(msg *beehivemodel.Message) error {
	switch msg.Router.Source {
	case metaserver.MetaServerSource:
		beehivecontext.Send(modules.DynamicControllerModuleName, *msg)
	case model.ResTwin:
		beehivecontext.SendToGroup(modules.DeviceControllerModuleGroup, *msg)
	default:
		beehivecontext.SendToGroup(modules.EdgeControllerGroupName, *msg)
	}
	return nil
}
