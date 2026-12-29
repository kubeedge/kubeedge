/*
Copyright 2026 The KubeEdge Authors.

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
	"sync"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"

	"github.com/kubeedge/api/apis/reliablesyncs/v1alpha1"
	"github.com/kubeedge/api/client/clientset/versioned/fake"
	synclisters "github.com/kubeedge/api/client/listers/reliablesyncs/v1alpha1"
	beehivemodel "github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common"
	tf "github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common/testing"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/session"
	mockcon "github.com/kubeedge/kubeedge/pkg/viaduct/pkg/conn/testing"
)

// the edge acknowledged the DELETE, but the API refused to delete the ObjectSync.
// The next UPDATE has the same resourceVersion and must still reach the node.
func TestUpdateAfterFailedObjectSyncDelete(t *testing.T) {
	tests := []struct {
		name            string
		deleteFailures  int
		otherSource     bool
		updateBeforeAck bool
	}{
		{name: "objectsync delete works"},
		{name: "objectsync delete fails once", deleteFailures: 1},
		{name: "objectsync delete keeps failing", deleteFailures: 1000},
		{name: "update replaces the delete before its ack", deleteFailures: 1000, updateBeforeAck: true},
		{name: "delete of another source is not sent again", deleteFailures: 1000, otherSource: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			deleteMsg := tf.FromPolicyController(tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "4"), "delete"))
			if test.otherSource {
				deleteMsg = tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "4"), "delete")
			}
			updateMsg := tf.FromPolicyController(tf.NewPodMessage(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "4"), "update"))

			client := &fake.Clientset{}
			initial := []*v1alpha1.ObjectSync{
				tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "4"), "Pod"),
			}
			reactorErrors := tf.NoErrors
			for i := 0; i < test.deleteFailures; i++ {
				reactorErrors = append(reactorErrors, tf.ReactorError{Verb: "delete", Resource: "objectsyncs", Error: apierrors.NewUnauthorized("Unauthorized")})
			}
			reactor := tf.NewObjectSyncReactor(client, reactorErrors)
			reactor.AddObjectSyncs(initial)
			objectSyncIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
			for _, objectSync := range initial {
				_ = objectSyncIndexer.Add(objectSync)
			}

			nmp := common.InitNodeMessagePool(tf.TestNodeID)
			mockController := gomock.NewController(t)
			defer mockController.Finish()
			mockConn := mockcon.NewMockConnection(mockController)
			mockConn.EXPECT().Close().AnyTimes()
			nodeSession := session.NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)
			manager := session.NewSessionManager(10)
			manager.AddSession(nodeSession)

			dispatcher := &messageDispatcher{
				reliableClient:          client,
				SessionManager:          manager,
				objectSyncLister:        synclisters.NewObjectSyncLister(objectSyncIndexer),
				clusterObjectSyncLister: synclisters.NewClusterObjectSyncLister(cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})),
			}
			dispatcher.AddNodeMessagePool(tf.TestNodeID, nmp)

			var lock sync.Mutex
			var sent []string
			mockConn.EXPECT().WriteMessageAsync(gomock.Any()).DoAndReturn(func(msg *beehivemodel.Message) error {
				lock.Lock()
				sent = append(sent, msg.GetOperation()+"/"+msg.GetResourceVersion())
				first := len(sent) == 1
				lock.Unlock()
				if first && test.updateBeforeAck {
					dispatcher.enqueueAckMessage(tf.TestNodeID, updateMsg)
				}
				nodeSession.ReceiveMessageAck(msg.GetID())
				return nil
			}).AnyTimes()

			wg := sync.WaitGroup{}
			stopCh := make(chan struct{})
			wg.Add(2)
			go func() {
				defer wg.Done()
				nodeSession.Start()
			}()
			go func() {
				defer wg.Done()
				ticker := time.NewTicker(tf.NormalSendKeepaliveInterval)
				defer ticker.Stop()
				for {
					select {
					case <-ticker.C:
						nodeSession.KeepAliveMessage()
					case <-stopCh:
						return
					}
				}
			}()

			lastSent := func() string {
				lock.Lock()
				defer lock.Unlock()
				if len(sent) == 0 {
					return ""
				}
				return sent[len(sent)-1]
			}
			// Poll rather than sleep, so a slow runner does not fail the test.
			waitFor := func(what string, done func() bool) {
				err := wait.PollUntilContextTimeout(context.Background(), 20*time.Millisecond, 3*time.Second, true,
					func(context.Context) (bool, error) { return done(), nil })
				if err != nil {
					lock.Lock()
					defer lock.Unlock()
					t.Fatalf("%s: sent %v", what, sent)
				}
			}

			dispatcher.enqueueAckMessage(tf.TestNodeID, deleteMsg)
			waitFor("delete not sent", func() bool { return lastSent() != "" })
			// Let the lister see what is left of the ObjectSync, as the informer would.
			time.Sleep(200 * time.Millisecond)
			for _, objectSync := range initial {
				_, err := client.ReliablesyncsV1alpha1().ObjectSyncs(objectSync.Namespace).Get(context.Background(), objectSync.Name, metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					_ = objectSyncIndexer.Delete(objectSync)
				}
			}
			switch {
			case test.updateBeforeAck:
				waitFor("update not sent last", func() bool { return lastSent() == "update/4" })
			case test.otherSource:
				lock.Lock()
				if len(sent) != 1 {
					t.Errorf("want one delete, sent %v", sent)
				}
				lock.Unlock()
			default:
				dispatcher.enqueueAckMessage(tf.TestNodeID, updateMsg)
				waitFor("update not sent last", func() bool { return lastSent() == "update/4" })
			}

			close(stopCh)
			nodeSession.Terminating()
			wg.Wait()
		})
	}
}
