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

	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	metaManagerConfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/config"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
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
