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
	"sync"
	"sync/atomic"
	"testing"

	"github.com/golang/mock/gomock"

	"github.com/kubeedge/api/client/clientset/versioned/fake"
	"github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common"
	tf "github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common/testing"
	mockcon "github.com/kubeedge/kubeedge/pkg/viaduct/pkg/conn/testing"
)

func TestGetAddSession(t *testing.T) {
	client := &fake.Clientset{}
	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	mockController := gomock.NewController(t)
	mockConn := mockcon.NewMockConnection(mockController)
	session := NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)

	manager := NewSessionManager(10)
	manager.AddSession(session)

	actualSession, exist := manager.GetSession(tf.TestNodeID)
	if !exist {
		t.Errorf("expected session exist but got not found")
	}
	if actualSession != session {
		t.Errorf("expected: %#v, got: %#v", session, actualSession)
	}
}

func TestDeleteSession(t *testing.T) {
	client := &fake.Clientset{}
	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	mockController := gomock.NewController(t)
	mockConn := mockcon.NewMockConnection(mockController)
	session := NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)

	manager := NewSessionManager(10)
	manager.AddSession(session)
	manager.DeleteSession(session)

	_, exist := manager.GetSession(tf.TestNodeID)
	if exist {
		t.Errorf("expected session not exist but got it")
	}
}

// TestDeleteSessionDuringReconnect races the cleanup of a node's old session against
// AddSession for its new session, as happens when a node reconnects. Whichever runs
// first, the new session must stay registered and be counted once.
func TestDeleteSessionDuringReconnect(t *testing.T) {
	client := &fake.Clientset{}
	mockController := gomock.NewController(t)

	newSession := func() *NodeSession {
		mockConn := mockcon.NewMockConnection(mockController)
		mockConn.EXPECT().Close().Return(nil).AnyTimes()
		nmp := common.InitNodeMessagePool(tf.TestNodeID)
		return NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)
	}

	for i := 0; i < 500; i++ {
		manager := NewSessionManager(10)
		oldSession, reconnected := newSession(), newSession()
		manager.AddSession(oldSession)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			manager.DeleteSession(oldSession)
		}()
		go func() {
			defer wg.Done()
			manager.AddSession(reconnected)
		}()
		wg.Wait()

		actual, exist := manager.GetSession(tf.TestNodeID)
		if !exist || actual != reconnected {
			t.Fatalf("iteration %d: the new session was removed by the cleanup of the old one", i)
		}
		if n := atomic.LoadInt32(&manager.NodeNumber); n != 1 {
			t.Fatalf("iteration %d: expected 1 connected node, got %d", i, n)
		}
	}
}

func TestManager_KeepAliveMessage(t *testing.T) {
	client := &fake.Clientset{}
	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	mockController := gomock.NewController(t)
	mockConn := mockcon.NewMockConnection(mockController)
	session := NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)

	manager := NewSessionManager(10)
	manager.AddSession(session)

	err := manager.KeepAliveMessage(tf.TestNodeID)
	if err != nil {
		t.Errorf("expected no err but got err %v", err)
	}

	err = manager.KeepAliveMessage("no-found-node")
	if err == nil {
		t.Errorf("expected err but got nil")
	}
}

func TestManager_ReceiveMessageAck(t *testing.T) {
	client := &fake.Clientset{}
	nmp := common.InitNodeMessagePool(tf.TestNodeID)
	mockController := gomock.NewController(t)
	mockConn := mockcon.NewMockConnection(mockController)
	session := NewNodeSession(tf.TestNodeID, tf.TestProjectID, mockConn, tf.KeepaliveInterval, nmp, client)

	manager := NewSessionManager(10)
	manager.AddSession(session)

	err := manager.ReceiveMessageAck(tf.TestNodeID, "a3a93951-a717-4951-a7ad-f0b6b50d14ac")
	if err != nil {
		t.Errorf("expected no err but got err %v", err)
	}

	err = manager.ReceiveMessageAck("no-found-node", "a3a93951-a717-4951-a7ad-f0b6b50d14ac")
	if err == nil {
		t.Errorf("expected err but got nil")
	}
}
