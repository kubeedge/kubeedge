/*
Copyright 2018 The KubeEdge Authors.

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
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/beehive/pkg/common"
	"github.com/kubeedge/beehive/pkg/core"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	commodule "github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	metaManagerConfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/config"
)

// metaModule is metamanager implementation of Module interface
var metaModule core.Module

func init() {
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	add := &common.ModuleInfo{
		ModuleName: commodule.MetaManagerModuleName,
		ModuleType: common.MsgCtxTypeChannel,
	}
	beehiveContext.AddModule(add)
}

func TestNameAndGroup(t *testing.T) {
	modules := core.GetModules()
	core.Register(&metaManager{enable: true})
	for name, module := range modules {
		if name == commodule.MetaManagerModuleName {
			metaModule = module.GetModule()
			break
		}
	}
	t.Run("TestNameAndGroup", func(t *testing.T) {
		if metaModule == nil {
			t.Errorf("failed to register to beehive")
			return
		}
		if commodule.MetaManagerModuleName != metaModule.Name() {
			t.Errorf("Name of module is not correct wanted: %v and got: %v", commodule.MetaManagerModuleName, metaModule.Name())
			return
		}
		if commodule.MetaGroup != metaModule.Group() {
			t.Errorf("Group of module is not correct wanted: %v and got: %v", commodule.MetaGroup, metaModule.Group())
		}
	})
}

// TestProcessPatchWithoutStatus: a pod patch without a status goes to the cloud, but not over the
// stored status patch: without a metaService any use of the database panics.
func TestProcessPatchWithoutStatus(t *testing.T) {
	const hub = "websocket"
	metaManagerConfig.InitConfigure(v1alpha2.NewDefaultEdgeCoreConfig().Modules.MetaManager)
	beehiveContext.AddModule(&common.ModuleInfo{ModuleName: hub, ModuleType: common.MsgCtxTypeChannel})
	beehiveContext.AddModuleGroup(hub, commodule.HubGroup)
	connect.SetConnected(true)
	defer connect.SetConnected(false)

	msg := model.NewMessage("").BuildRouter(commodule.EdgedModuleName, commodule.MetaGroup, "test/"+model.ResourceTypePodPatch+"/a", model.PatchOperation).
		FillBody(`{"metadata":{"uid":"uid-a"}}`)
	(&metaManager{}).processPatch(*msg)
	got, err := beehiveContext.Receive(hub)
	assert.NoError(t, err)
	assert.Equal(t, msg.GetID(), got.GetID())

	for patch, want := range map[string]bool{`{}`: false, `{"metadata":{"uid":"a"}}`: false, `{"status":{}}`: true, `no JSON`: true} {
		assert.Equal(t, want, hasStatus(msg.FillBody(patch)), patch)
	}
}
