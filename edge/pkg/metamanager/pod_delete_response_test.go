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

package metamanager

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	edgecorev1alpha2 "github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"

	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	metaManagerConfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/config"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

const cloudGroupModule = "podDeleteTestCloud"

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "metamanager-test")
	if err != nil {
		panic(err)
	}
	dao.Init(filepath.Join(dir, "edgecore.db"), &edgecorev1alpha2.MetaManager{Enable: true})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func setupPodDeleteTest(t *testing.T) {
	t.Helper()
	metaManagerConfig.Config.ContextSendGroup = "podDeleteTestHub"
	for _, name := range []string{modules.EdgedModuleName, cloudGroupModule} {
		beehiveContext.AddModule(&common.ModuleInfo{
			ModuleName: name,
			ModuleType: common.MsgCtxTypeChannel,
		})
	}
	beehiveContext.AddModuleGroup(cloudGroupModule, string(metaManagerConfig.Config.ContextSendGroup))

	// Pod deletes from edged are only forwarded to the cloud while connected.
	wasConnected := connect.IsConnected()
	connect.SetConnected(true)
	t.Cleanup(func() {
		connect.SetConnected(wasConnected)
	})
}

func receiveWithin(t *testing.T, module string, timeout time.Duration) (model.Message, bool) {
	t.Helper()
	type result struct {
		msg model.Message
		err error
	}
	ch := make(chan result, 1)
	go func() {
		msg, err := beehiveContext.Receive(module)
		ch <- result{msg, err}
	}()
	select {
	case r := <-ch:
		return r.msg, r.err == nil
	case <-time.After(timeout):
		return model.Message{}, false
	}
}

// A pod delete sent by edged with SendSync must get the cloud's response,
// instead of timing out while metamanager only forwards the delete.
func TestPodDeleteFromEdgedGetsCloudResponse(t *testing.T) {
	setupPodDeleteTest(t)
	mm := newMetaManager(true)

	resource := "default/" + model.ResourceTypePod + "/pod-delete-sync"
	req := model.NewMessage("").BuildRouter(modules.EdgedModuleName, modules.MetaGroup, resource, model.DeleteOperation)
	reqID := req.GetID()

	type syncResult struct {
		resp model.Message
		err  error
	}
	done := make(chan syncResult, 1)
	go func() {
		resp, err := beehiveContext.SendSync(modules.MetaManagerModuleName, *req, 5*time.Second)
		done <- syncResult{resp, err}
	}()

	msg, ok := receiveWithin(t, modules.MetaManagerModuleName, 3*time.Second)
	if !ok {
		t.Fatal("metamanager did not receive the pod delete")
	}
	mm.process(msg)

	forwarded, ok := receiveWithin(t, cloudGroupModule, 3*time.Second)
	if !ok {
		t.Fatal("pod delete was not forwarded to the cloud")
	}
	if forwarded.GetID() != reqID {
		t.Fatalf("forwarded message id = %s, want %s", forwarded.GetID(), reqID)
	}

	// The cloud answers with a response whose parent is the delete request.
	cloudResp := model.NewMessage(reqID).
		BuildRouter(CloudControllerModel, modules.MetaGroup, resource, model.ResponseOperation).
		FillBody("OK")
	mm.process(*cloudResp)

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("edged did not get a response to the pod delete: %v", r.err)
		}
		if got := r.resp.GetContent(); got != "OK" {
			t.Fatalf("response content = %v, want OK", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("edged is still waiting for the pod delete response")
	}
}

// A pod delete response that does not answer a sync delete from edged is
// still delivered to edged as a normal message.
func TestPodDeleteResponseWithoutPendingSyncGoesToEdged(t *testing.T) {
	setupPodDeleteTest(t)
	mm := newMetaManager(true)

	resource := "default/" + model.ResourceTypePod + "/pod-delete-async"
	cloudResp := model.NewMessage("unrelated-parent").
		BuildRouter(CloudControllerModel, modules.MetaGroup, resource, model.ResponseOperation).
		FillBody("OK")
	mm.process(*cloudResp)

	got, ok := receiveWithin(t, modules.EdgedModuleName, 3*time.Second)
	if !ok {
		t.Fatal("pod delete response was not delivered to edged")
	}
	if got.GetID() != cloudResp.GetID() {
		t.Fatalf("edged got message %s, want %s", got.GetID(), cloudResp.GetID())
	}
}

type syncDeleteResult struct {
	resp model.Message
	err  error
}

// sendPodDeleteFromEdged sends a sync pod delete from edged and lets
// metamanager process it. It returns the request ID and a channel that
// receives the sync result.
func sendPodDeleteFromEdged(t *testing.T, mm *metaManager, pod string) (string, <-chan syncDeleteResult) {
	t.Helper()
	resource := "default/" + model.ResourceTypePod + "/" + pod
	req := model.NewMessage("").BuildRouter(modules.EdgedModuleName, modules.MetaGroup, resource, model.DeleteOperation)
	done := make(chan syncDeleteResult, 1)
	go func() {
		resp, err := beehiveContext.SendSync(modules.MetaManagerModuleName, *req, 5*time.Second)
		done <- syncDeleteResult{resp, err}
	}()

	msg, ok := receiveWithin(t, modules.MetaManagerModuleName, 3*time.Second)
	if !ok {
		t.Fatal("metamanager did not receive the pod delete")
	}
	mm.process(msg)
	return req.GetID(), done
}

// A sync pod delete from edged is rejected right away when the edge is
// offline, and it is not remembered as pending.
func TestPodDeleteFromEdgedOfflineReturnsConnectionLost(t *testing.T) {
	setupPodDeleteTest(t)
	connect.SetConnected(false)
	mm := newMetaManager(true)

	reqID, done := sendPodDeleteFromEdged(t, mm, "pod-delete-offline")

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("edged did not get a response to the offline pod delete: %v", r.err)
		}
		if got, ok := r.resp.GetContent().(string); !ok || got != connect.ErrConnectionLost.Error() {
			t.Fatalf("response content = %v, want %q", r.resp.GetContent(), connect.ErrConnectionLost.Error())
		}
	case <-time.After(6 * time.Second):
		t.Fatal("edged is still waiting for the offline pod delete response")
	}
	if _, ok := pendingEdgedPodDeletes.Load(reqID); ok {
		t.Fatal("offline pod delete was left in pendingEdgedPodDeletes")
	}
	if _, ok := receiveWithin(t, cloudGroupModule, 200*time.Millisecond); ok {
		t.Fatal("offline pod delete was forwarded to the cloud")
	}
}

// If the cloud's response cannot be handled, the pending entry is removed.
func TestPodDeleteResponseHandleMessageErrorClearsPending(t *testing.T) {
	setupPodDeleteTest(t)
	mm := newMetaManager(true)

	reqID, done := sendPodDeleteFromEdged(t, mm, "pod-delete-handle-error")
	if _, ok := receiveWithin(t, cloudGroupModule, 3*time.Second); !ok {
		t.Fatal("pod delete was not forwarded to the cloud")
	}
	if _, ok := pendingEdgedPodDeletes.Load(reqID); !ok {
		t.Fatal("pod delete was not recorded in pendingEdgedPodDeletes")
	}

	// Make saving the response fail.
	db := dao.GetDB()
	if err := db.Migrator().DropTable(&models.Meta{}); err != nil {
		t.Fatalf("drop meta table: %v", err)
	}
	t.Cleanup(func() {
		if err := db.AutoMigrate(&models.Meta{}); err != nil {
			t.Errorf("restore meta table: %v", err)
		}
	})

	resource := "default/" + model.ResourceTypePod + "/pod-delete-handle-error"
	cloudResp := model.NewMessage(reqID).
		BuildRouter(CloudControllerModel, modules.MetaGroup, resource, model.ResponseOperation).
		FillBody("OK")
	mm.process(*cloudResp)

	if _, ok := pendingEdgedPodDeletes.Load(reqID); ok {
		t.Fatal("pending entry was not removed after handleMessage failed")
	}

	// The caller is not answered, so let its SendSync finish before the next test.
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("edged sync call did not finish")
	}
}

// A pending entry is removed when the cloud does not reply before the timeout.
func TestPendingPodDeleteExpiresWithoutCloudResponse(t *testing.T) {
	setupPodDeleteTest(t)
	mm := newMetaManager(true)

	oldTimeout := pendingEdgedPodDeleteTimeout
	pendingEdgedPodDeleteTimeout = 50 * time.Millisecond
	t.Cleanup(func() {
		pendingEdgedPodDeleteTimeout = oldTimeout
	})

	reqID, done := sendPodDeleteFromEdged(t, mm, "pod-delete-timeout")
	if _, ok := receiveWithin(t, cloudGroupModule, 3*time.Second); !ok {
		t.Fatal("pod delete was not forwarded to the cloud")
	}
	if _, ok := pendingEdgedPodDeletes.Load(reqID); !ok {
		t.Fatal("pod delete was not recorded in pendingEdgedPodDeletes")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := pendingEdgedPodDeletes.Load(reqID); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pending entry was not removed after the timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}

	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("edged sync call did not finish")
	}
}
