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
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/beehive/pkg/common"
	"github.com/kubeedge/beehive/pkg/core"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/common/types"
	commodule "github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	metamanagerconfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/config"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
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

func TestProcessRemoteReplies(t *testing.T) {
	dao.Init("file:metamanager-process-remote?mode=memory&cache=shared", &v1alpha2.MetaManager{Enable: true})
	const cloud = "testcloud"
	for _, module := range []string{cloud, commodule.EdgedModuleName} {
		beehiveContext.AddModule(&common.ModuleInfo{ModuleName: module, ModuleType: common.MsgCtxTypeChannel})
	}
	replies := make(chan model.Message, 64)
	receiverDone := make(chan struct{})
	t.Cleanup(func() {
		beehiveContext.Cleanup(cloud)
		beehiveContext.Cleanup(commodule.EdgedModuleName)
		<-receiverDone
	})
	go func() {
		defer close(receiverDone)
		for {
			msg, err := beehiveContext.Receive(commodule.EdgedModuleName)
			if err != nil {
				return
			}
			replies <- msg
		}
	}()
	sendModule, queryTimeout := metamanagerconfig.Config.ContextSendModule, metamanagerconfig.Config.RemoteQueryTimeout
	t.Cleanup(func() {
		metamanagerconfig.Config.ContextSendModule, metamanagerconfig.Config.RemoteQueryTimeout = sendModule, queryTimeout
	})
	metamanagerconfig.Config.ContextSendModule = cloud
	metamanagerconfig.Config.RemoteQueryTimeout = 2
	m := &metaManager{enable: true, metaService: dbclient.NewMetaService()}

	request := func(t *testing.T, resource, operation string, reply interface{}) model.Message {
		t.Helper()
		answered := make(chan struct{})
		defer close(answered)
		go func() {
			req, err := beehiveContext.Receive(cloud)
			if err != nil {
				return
			}
			resp := model.NewMessage(req.GetID()).
				BuildRouter("edgecontroller", "resource", req.GetResource(), model.ResponseOperation).
				FillBody(reply)
			// SendResp drops a reply sent before SendSync waits for it, so resend until the caller is answered.
			for {
				beehiveContext.SendResp(*resp)
				select {
				case <-answered:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		}()

		req := model.NewMessage("").BuildRouter(commodule.EdgedModuleName, commodule.MetaGroup, resource, operation)
		m.processRemote(*req)
		timeout := time.After(3 * time.Second)
		for {
			select {
			case resp := <-replies:
				if resp.GetParentID() == req.GetID() {
					return resp
				}
			case <-timeout:
				t.Fatal("the caller got no reply")
			}
		}
	}

	pvResource := "default/persistentvolume/pv-remote"
	leaseResource := "kube-node-lease/lease/node-remote"
	t.Cleanup(func() {
		require.NoError(t, m.metaService.DeleteMetaByKey(pvResource))
		require.NoError(t, m.metaService.DeleteMetaByKey(leaseResource))
	})
	pv := map[string]interface{}{"kind": "PersistentVolume", "apiVersion": "v1", "metadata": map[string]interface{}{"name": "pv-remote"}}
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "node-remote", Namespace: "kube-node-lease"}}
	pvs := schema.GroupResource{Resource: "persistentvolumes"}
	leases := schema.GroupResource{Group: "coordination.k8s.io", Resource: "leases"}
	notFound := apierrors.NewNotFound(pvs, "pv-remote")

	cases := []struct {
		name      string
		resource  string
		operation string
		reply     interface{}
		cached    interface{}
	}{
		{"object", pvResource, model.QueryOperation, pv, pv},
		{"api error", pvResource, model.QueryOperation, apierrors.NewForbidden(pvs, "pv-remote", errors.New("denied")), nil},
		{"non-api error", pvResource, model.QueryOperation, &url.Error{Op: "Get", URL: "https://apiserver", Err: errors.New("refused")}, nil},
		{"text error", leaseResource, model.InsertOperation, "unmarshal message content failed", nil},
		{"acknowledgement", leaseResource, model.UpdateOperation, "OK", nil},
		{"not found", pvResource, model.QueryOperation, notFound, notFound},
		{"object response", leaseResource, model.InsertOperation, &types.ObjectResp{Object: lease}, lease},
		{"object response error", leaseResource, model.InsertOperation, &types.ObjectResp{Err: apierrors.NewConflict(leases, "node-remote", errors.New("changed"))}, nil},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.reply)
		require.NoError(t, err)
		var decoded interface{}
		require.NoError(t, json.Unmarshal(raw, &decoded))
		if text, ok := tc.reply.(string); ok {
			raw = []byte(text)
		}
		// The cloud's reply arrives decoded from JSON over WebSocket and as raw bytes over QUIC.
		for transport, content := range map[string]interface{}{"websocket": decoded, "quic": raw} {
			t.Run(tc.name+" over "+transport, func(t *testing.T) {
				const old = `{"old":true}`
				require.NoError(t, m.metaService.InsertOrUpdate(&models.Meta{Key: tc.resource, Type: strings.Split(tc.resource, "/")[1], Value: old}))

				resp := request(t, tc.resource, tc.operation, content)
				assert.Equal(t, model.ResponseOperation, resp.GetOperation())
				assert.Equal(t, content, resp.GetContent())

				want := []byte(old)
				if tc.cached != nil {
					want, err = json.Marshal(tc.cached)
					require.NoError(t, err)
				}
				metas, err := m.metaService.QueryMeta("key", tc.resource)
				require.NoError(t, err)
				require.Len(t, *metas, 1)
				assert.JSONEq(t, string(want), (*metas)[0])
			})
		}
	}

	t.Run("cache write failure", func(t *testing.T) {
		db := dao.GetDB()
		require.NoError(t, db.Exec("CREATE TRIGGER remote_write_failure BEFORE INSERT ON meta WHEN NEW.key = '"+pvResource+"' BEGIN SELECT RAISE(ABORT, 'write failed'); END").Error)
		t.Cleanup(func() { require.NoError(t, db.Exec("DROP TRIGGER remote_write_failure").Error) })

		resp := request(t, pvResource, model.QueryOperation, pv)
		assert.Equal(t, model.ResponseErrorOperation, resp.GetOperation())
	})
}
