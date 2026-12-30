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
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/reliablesyncs/v1alpha1"
	"github.com/kubeedge/api/client/clientset/versioned/fake"
	syncinformer "github.com/kubeedge/api/client/informers/externalversions"
	synclisters "github.com/kubeedge/api/client/listers/reliablesyncs/v1alpha1"
	beehivemodel "github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common"
	tf "github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common/testing"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/session"
	"github.com/kubeedge/kubeedge/cloud/pkg/synccontroller"
	mockcon "github.com/kubeedge/kubeedge/pkg/viaduct/pkg/conn/testing"
)

func TestNoAckRequired(t *testing.T) {
	tests := []struct {
		name    string
		message *beehivemodel.Message
		want    bool
	}{
		{
			name:    "list pod message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/podlist", "response"),
			want:    true,
		},
		{
			name:    "membership message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/membership/detail", "response"),
			want:    true,
		},
		{
			name:    "twin/cloud_updated message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/twin/cloud_updated/detail", "response"),
			want:    true,
		},
		{
			name:    "serviceaccounttoken message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/serviceaccounttoken/default", "response"),
			want:    true,
		},
		{
			name:    "volume operation message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/volume/volume-test", "createvolume"),
			want:    true,
		},
		{
			name:    "applicationResponse message",
			message: beehivemodel.NewMessage("").SetResourceOperation("/node/edge-test/ignore/Application/ignore", "applicationResponse"),
			want:    true,
		},
		{
			name:    "user data message",
			message: beehivemodel.NewMessage("router").SetRoute("", "user"),
			want:    true,
		},
		{
			name:    "response ok message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/node/edge-node", "response").FillBody("OK"),
			want:    true,
		},
		{
			name:    "node message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/node/edge-node", "response").SetRoute("edgecontroller", "resource"),
			want:    true,
		},
		{
			name:    "response error message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/node/edge-node", "response").FillBody(fmt.Errorf("error")),
			want:    true,
		},
		{
			name:    "normal pod update",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/pod/test-pod", "update").SetRoute("edgecontroller", "resource"),
			want:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := noAckRequired(tt.message); got != tt.want {
				t.Errorf("noAckRequired() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetNodeID(t *testing.T) {
	tests := []struct {
		name    string
		message *beehivemodel.Message
		want    string
		wantErr bool
	}{
		{
			name:    "normal message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/pod/test-pod", "update").SetRoute("edgecontroller", "resource"),
			want:    "edge-node",
			wantErr: false,
		},
		{
			name:    "normal message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/default/configmap/kube-root-ca.crt", "update").SetRoute("edgecontroller", "resource"),
			want:    "edge-node",
			wantErr: false,
		},
		{
			name:    "normal message",
			message: beehivemodel.NewMessage("").SetResourceOperation("node/edge-node/membership/detail", "update").SetRoute("devicecontroller", "resource"),
			want:    "edge-node",
			wantErr: false,
		},
		{
			name:    "bad message",
			message: beehivemodel.NewMessage("").SetResourceOperation("edge-node/membership/detail", "update").SetRoute("edgecontroller", "resource"),
			want:    "",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetNodeID(tt.message)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetNodeID() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if got != tt.want {
				t.Errorf("GetNodeID() got = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEnqueueAckMessage(t *testing.T) {
	normalMsg1 := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "update")
	normalMsg2 := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "update")
	normalMsg3 := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestDiffPodUID, "3"), "update")
	deleteMsg := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "4"), "delete")
	respMsg := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "5"), "response")
	invalidMsg := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, ""), "update")

	tests := []tf.TestCase{
		{
			Name:                 "invalid message arrives",
			InitialObjectSyncs:   tf.NoObjectSyncs,
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{},
			CurrentArriveMessage: invalidMsg,
			ExpectedObjectSyncs:  tf.NoObjectSyncs,
			ExpectedStoreMessage: nil,
		},
		{
			Name: "delete resource message arrives",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{},
			CurrentArriveMessage: deleteMsg,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ExpectedStoreMessage: deleteMsg,
		},
		{
			Name: "response message arrives",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{},
			CurrentArriveMessage: respMsg,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ExpectedStoreMessage: respMsg,
		},
		{
			Name:                 "new message first arrives and no message in store",
			InitialObjectSyncs:   tf.NoObjectSyncs,
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{},
			CurrentArriveMessage: normalMsg1,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "0"), "Pod"),
			},
			ExpectedStoreMessage: normalMsg1,
		},
		{
			Name: "message with large resource version than already exist objectSync arrives, no message in store",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{},
			CurrentArriveMessage: normalMsg2,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ExpectedStoreMessage: normalMsg2,
		},
		{
			Name: "message with small resource version than already exist objectSync arrives, no message in store",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{},
			CurrentArriveMessage: normalMsg1,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ExpectedStoreMessage: nil,
		},
		{
			Name: "message already exist in store and new message that resource version large than exist arrives",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{normalMsg1},
			CurrentArriveMessage: normalMsg2,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			},
			ExpectedStoreMessage: normalMsg2,
		},
		{
			Name: "message already exist in store and new message that resource version less than exist arrives",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{normalMsg2},
			CurrentArriveMessage: normalMsg1,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ExpectedStoreMessage: normalMsg2,
		},
		{
			Name: "message already exist in store and new delete resource message arrives",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{normalMsg2},
			CurrentArriveMessage: deleteMsg,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ExpectedStoreMessage: deleteMsg,
		},
		{
			Name: "delete message already exist in store and new message with same resource name but diff UID arrives",
			InitialObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			},
			ReactorErrors:        tf.NoErrors,
			InitialMessages:      []*beehivemodel.Message{normalMsg2},
			CurrentArriveMessage: normalMsg3,
			ExpectedObjectSyncs: []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestDiffPodUID, "0"), "Pod"),
			},
			ExpectedStoreMessage: normalMsg3,
		},
	}

	executeTest := func(t *testing.T, test tf.TestCase) {
		// Initialize the dispatcher
		client := &fake.Clientset{}

		nmp := common.InitNodeMessagePool(tf.TestNodeID)
		mockController := gomock.NewController(t)
		defer mockController.Finish()

		mockConn := mockcon.NewMockConnection(mockController)
		nodeSession := session.NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)

		manager := session.NewSessionManager(10)
		manager.AddSession(nodeSession)

		// init objectSync lister.
		objectSyncIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
		for _, objectSync := range test.InitialObjectSyncs {
			_ = objectSyncIndexer.Add(objectSync)
		}
		objectSyncLister := synclisters.NewObjectSyncLister(objectSyncIndexer)

		clusterObjectSyncIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
		clusterObjectSyncLister := synclisters.NewClusterObjectSyncLister(clusterObjectSyncIndexer)

		reactor := tf.NewObjectSyncReactor(client, test.ReactorErrors)
		reactor.AddObjectSyncs(test.InitialObjectSyncs)

		dispatcher := &messageDispatcher{
			reliableClient:          client,
			SessionManager:          manager,
			objectSyncLister:        objectSyncLister,
			clusterObjectSyncLister: clusterObjectSyncLister,
			syncRecordQueue:         newTestSyncRecordQueue(),
		}

		dispatcher.AddNodeMessagePool(tf.TestNodeID, nmp)

		// Add init message to node message pool
		for _, msg := range test.InitialMessages {
			messageKey, _ := common.AckMessageKeyFunc(msg)
			if err := nmp.AckMessageStore.Add(msg); err != nil {
				klog.Errorf("fail to add message %v nodeStore, err: %v", msg, err)
				return
			}
			nmp.AckMessageQueue.Add(messageKey)
		}

		dispatcher.enqueueAckMessage(tf.TestNodeID, test.CurrentArriveMessage)

		// Dispatching must not wait for the API server.
		if actions := client.Actions(); len(actions) != 0 {
			t.Errorf("Test %q: expected no API calls while dispatching, got %v", test.Name, actions)
		}
		drainSyncRecords(dispatcher)

		// Evaluate results
		if err := reactor.CheckObjectSyncs(test.ExpectedObjectSyncs); err != nil {
			t.Errorf("Test %q: %v", test.Name, err)
		}

		item, _, _ := nmp.AckMessageStore.Get(test.CurrentArriveMessage)
		if item == nil && test.ExpectedStoreMessage == nil {
			return
		}

		gotMessage := item.(*beehivemodel.Message)

		if !reflect.DeepEqual(gotMessage, test.ExpectedStoreMessage) {
			t.Errorf("Test %q: expected: %+v, got %+v", test.Name, test.ExpectedStoreMessage, gotMessage)
		}
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			executeTest(t, test)
		})
	}
}

func TestGetAddNodeMessagePool(t *testing.T) {
	// Initialize the dispatcher
	client := &fake.Clientset{}
	manager := session.NewSessionManager(10)

	objectSyncInformer := syncinformer.NewSharedInformerFactory(client, 0).Reliablesyncs().V1alpha1().ObjectSyncs()
	clusterObjectSyncInformer := syncinformer.NewSharedInformerFactory(client, 0).Reliablesyncs().V1alpha1().ClusterObjectSyncs()

	dispatcher := NewMessageDispatcher(manager, objectSyncInformer.Lister(), clusterObjectSyncInformer.Lister(), client)

	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	dispatcher.AddNodeMessagePool(tf.TestNodeID, nmp)

	actualPool := dispatcher.GetNodeMessagePool(tf.TestNodeID)

	if actualPool != nmp {
		t.Errorf("expected: %#v, got: %#v", nmp, actualPool)
	}
}

func TestDeleteNodeMessagePool(t *testing.T) {
	// Initialize the dispatcher
	client := &fake.Clientset{}
	manager := session.NewSessionManager(10)

	objectSyncInformer := syncinformer.NewSharedInformerFactory(client, 0).Reliablesyncs().V1alpha1().ObjectSyncs()
	clusterObjectSyncInformer := syncinformer.NewSharedInformerFactory(client, 0).Reliablesyncs().V1alpha1().ClusterObjectSyncs()

	dispatcher := &messageDispatcher{
		reliableClient:          client,
		SessionManager:          manager,
		objectSyncLister:        objectSyncInformer.Lister(),
		clusterObjectSyncLister: clusterObjectSyncInformer.Lister(),
	}

	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	dispatcher.AddNodeMessagePool(tf.TestNodeID, nmp)
	dispatcher.DeleteNodeMessagePool(tf.TestNodeID, nmp)

	_, exist := dispatcher.NodeMessagePools.Load(tf.TestNodeID)
	if exist {
		t.Errorf("expected pool not exist but got it")
	}
}

// newTestSyncRecordQueue retries without delay, so tests can drain it synchronously.
func newTestSyncRecordQueue() workqueue.TypedRateLimitingInterface[syncRecord] {
	return newSyncRecordQueue(workqueue.NewTypedItemExponentialFailureRateLimiter[syncRecord](0, 0))
}

func drainSyncRecords(md *messageDispatcher) {
	for md.syncRecordQueue.Len() > 0 {
		md.processNextSyncRecord()
	}
}

func newTestDispatcher(client *fake.Clientset, cachedObjectSyncs ...*v1alpha1.ObjectSync) *messageDispatcher {
	objectSyncIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, objectSync := range cachedObjectSyncs {
		_ = objectSyncIndexer.Add(objectSync)
	}
	clusterObjectSyncIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	return &messageDispatcher{
		reliableClient:          client,
		objectSyncLister:        synclisters.NewObjectSyncLister(objectSyncIndexer),
		clusterObjectSyncLister: synclisters.NewClusterObjectSyncLister(clusterObjectSyncIndexer),
		syncRecordQueue:         newTestSyncRecordQueue(),
	}
}

// actionVerbs returns the API calls made by the client, e.g. "create" or "update/status".
func actionVerbs(client *fake.Clientset) []string {
	var verbs []string
	for _, action := range client.Actions() {
		verb := action.GetVerb()
		if action.GetSubresource() != "" {
			verb += "/" + action.GetSubresource()
		}
		verbs = append(verbs, verb)
	}
	return verbs
}

func TestInitObjectSync(t *testing.T) {
	podMsg := tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "5"), "update")
	record := newSyncRecord(tf.TestNamespace, synccontroller.BuildObjectSyncName(tf.TestNodeID, tf.TestPodUID), podMsg)
	objectSyncWithVersion := func(version string) *v1alpha1.ObjectSync {
		return tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, version), "Pod")
	}

	tests := []struct {
		name            string
		cached          []*v1alpha1.ObjectSync
		stored          []*v1alpha1.ObjectSync
		reactorErrors   []tf.ReactorError
		expected        []*v1alpha1.ObjectSync
		expectedActions []string
	}{
		{
			name:            "objectSync does not exist",
			expected:        []*v1alpha1.ObjectSync{objectSyncWithVersion("0")},
			expectedActions: []string{"create", "update/status"},
		},
		{
			name:     "objectSync with status is in the cache",
			cached:   []*v1alpha1.ObjectSync{objectSyncWithVersion("5")},
			stored:   []*v1alpha1.ObjectSync{objectSyncWithVersion("5")},
			expected: []*v1alpha1.ObjectSync{objectSyncWithVersion("5")},
		},
		{
			name:            "edge ACK created objectSync first, the cache has not caught up",
			stored:          []*v1alpha1.ObjectSync{objectSyncWithVersion("5")},
			expected:        []*v1alpha1.ObjectSync{objectSyncWithVersion("5")},
			expectedActions: []string{"create", "get"},
		},
		{
			name:            "objectSync exists without status",
			stored:          []*v1alpha1.ObjectSync{objectSyncWithVersion("")},
			expected:        []*v1alpha1.ObjectSync{objectSyncWithVersion("0")},
			expectedActions: []string{"create", "get", "update/status"},
		},
		{
			name: "create fails once",
			reactorErrors: []tf.ReactorError{
				{Verb: "create", Resource: "objectsyncs", Error: fmt.Errorf("api server unavailable")},
			},
			expected:        []*v1alpha1.ObjectSync{objectSyncWithVersion("0")},
			expectedActions: []string{"create", "create", "update/status"},
		},
		{
			name: "namespace is deleted",
			reactorErrors: []tf.ReactorError{
				{Verb: "create", Resource: "objectsyncs", Error: apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, tf.TestNamespace)},
			},
			expected:        tf.NoObjectSyncs,
			expectedActions: []string{"create"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fake.Clientset{}
			reactor := tf.NewObjectSyncReactor(client, test.reactorErrors)
			reactor.AddObjectSyncs(test.stored)
			dispatcher := newTestDispatcher(client, test.cached...)

			dispatcher.syncRecordQueue.Add(record)
			drainSyncRecords(dispatcher)

			assert.NoError(t, reactor.CheckObjectSyncs(test.expected))
			assert.Equal(t, test.expectedActions, actionVerbs(client))
		})
	}
}

// TestFirstSendLostOnDisconnect covers a node that disconnects before it ACKs a
// resource sent to it for the first time. Its message pool is dropped, so only
// syncController can resend the resource, which requires an objectSync with a status.
func TestFirstSendLostOnDisconnect(t *testing.T) {
	pod := tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "7")
	client := &fake.Clientset{}
	reactor := tf.NewObjectSyncReactor(client, tf.NoErrors)
	dispatcher := newTestDispatcher(client)
	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	dispatcher.AddNodeMessagePool(tf.TestNodeID, nmp)

	dispatcher.enqueueAckMessage(tf.TestNodeID, tf.NewPodMessage(pod, "update"))
	nmp.ShutDown()
	dispatcher.DeleteNodeMessagePool(tf.TestNodeID, nmp)
	drainSyncRecords(dispatcher)

	expected := tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "0"), "Pod")
	assert.NoError(t, reactor.CheckObjectSyncs([]*v1alpha1.ObjectSync{expected}))
	// syncController resends the pod when its version is newer than the objectSync status.
	assert.Equal(t, 1, synccontroller.CompareResourceVersion(pod.ResourceVersion, expected.Status.ObjectResourceVersion))
}

// TestObjectSyncWithACK runs the sync record initialization and the edge ACK
// (saveSuccessPoint) in both orders, for a namespaced and a cluster scoped
// resource. Either way, the sync records must end up with the ACKed versions.
func TestObjectSyncWithACK(t *testing.T) {
	pod := tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "5")
	node := tf.NewTestNodeResource(tf.TestClusterNodeName, tf.TestClusterNodeUID, "3")

	for _, ackFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("ackFirst=%v", ackFirst), func(t *testing.T) {
			client := &fake.Clientset{}
			reactor := tf.NewObjectSyncReactor(client, tf.NoErrors)
			clusterReactor := tf.NewClusterObjectSyncReactor(client)
			dispatcher := newTestDispatcher(client)
			nmp := common.InitNodeMessagePool(tf.TestNodeID)
			dispatcher.AddNodeMessagePool(tf.TestNodeID, nmp)

			dispatcher.enqueueAckMessage(tf.TestNodeID, tf.NewPodMessage(pod, "update"))
			dispatcher.enqueueAckMessage(tf.TestNodeID, tf.NewNodeMessage(node, "update"))
			assert.Empty(t, client.Actions(), "dispatching must not wait for the API server")
			if !ackFirst {
				drainSyncRecords(dispatcher)
			}

			mockController := gomock.NewController(t)
			mockConn := mockcon.NewMockConnection(mockController)
			mockConn.EXPECT().Close().Return(nil).AnyTimes()
			nodeSession := session.NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, time.Minute, nmp, client)
			mockConn.EXPECT().WriteMessageAsync(gomock.Any()).DoAndReturn(func(msg *beehivemodel.Message) error {
				nodeSession.ReceiveMessageAck(msg.GetID())
				return nil
			}).AnyTimes()
			done := make(chan struct{})
			go func() {
				defer close(done)
				nodeSession.Start()
			}()
			defer func() {
				nodeSession.Terminating()
				<-done
			}()

			acked := func() bool {
				return reactor.CheckObjectSyncs([]*v1alpha1.ObjectSync{tf.NewObjectSync(pod, "Pod")}) == nil &&
					clusterReactor.CheckClusterObjectSyncs([]*v1alpha1.ClusterObjectSync{tf.NewClusterObjectSync(node, "Node")}) == nil
			}
			assert.Eventually(t, acked, 2*time.Second, 10*time.Millisecond, "ACKed versions should be recorded")

			drainSyncRecords(dispatcher)
			assert.True(t, acked(), "initialization must not overwrite the ACKed versions")
		})
	}
}
