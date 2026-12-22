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

	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/client"
	metaManagerConfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/config"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kubeedge-metamanager")
	if err != nil {
		panic(err)
	}
	dao.Init(filepath.Join(dir, "meta.db"), &v1alpha2.MetaManager{Enable: true})
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// podTokenRequest is what kubelet asks for when it mounts a default token: no audiences.
func podTokenRequest(uid types.UID) *authenticationv1.TokenRequest {
	exp := int64(3607)
	return &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
		ExpirationSeconds: &exp,
		BoundObjectRef:    &authenticationv1.BoundObjectReference{Kind: "Pod", APIVersion: "v1", Name: "pod", UID: uid},
	}}
}

// issueToken is the API server's reply, with its default audiences filled in.
func issueToken(asked *authenticationv1.TokenRequest) *authenticationv1.TokenRequest {
	reply := asked.DeepCopy()
	reply.Spec.Audiences = []string{"https://kubernetes.default.svc"}
	reply.Status = authenticationv1.TokenRequestStatus{
		Token:               "token-" + string(asked.Spec.BoundObjectRef.UID),
		ExpirationTimestamp: metav1.NewTime(time.Now().Add(time.Hour).Truncate(time.Second)),
	}
	return reply
}

// A default token fetched while connected must be found by the same request offline.
func TestDefaultTokenIsServedOffline(t *testing.T) {
	const cloud = "fake-cloud"
	beehiveContext.AddModule(&common.ModuleInfo{ModuleName: cloud, ModuleType: common.MsgCtxTypeChannel})
	oldConfig := metaManagerConfig.Config
	metaManagerConfig.Config.ContextSendModule = cloud
	metaManagerConfig.Config.RemoteQueryTimeout = 10
	wasConnected := connect.IsConnected()
	connect.SetConnected(true)
	t.Cleanup(func() {
		metaManagerConfig.Config = oldConfig
		connect.SetConnected(wasConnected)
	})

	go func() {
		for {
			msg, err := beehiveContext.Receive(cloud)
			if err != nil {
				return
			}
			asked, err := tokenRequestFrom(&msg)
			if err != nil {
				t.Errorf("bad token request: %v", err)
				return
			}
			beehiveContext.SendResp(*msg.NewRespByMessage(&msg, issueToken(asked)))
		}
	}()
	go func() {
		m := &metaManager{enable: true, metaService: dbclient.NewMetaService()}
		for {
			msg, err := beehiveContext.Receive(modules.MetaManagerModuleName)
			if err != nil {
				return
			}
			m.processQuery(msg)
		}
	}()

	tokens := client.New().ServiceAccountToken()
	pods := []types.UID{"pod-a", "pod-b"}
	for _, uid := range pods {
		got, err := tokens.GetServiceAccountToken("default", "sa", podTokenRequest(uid))
		if err != nil {
			t.Fatalf("connected, %s: %v", uid, err)
		}
		if len(got.Spec.Audiences) != 1 {
			t.Errorf("connected, %s: audiences = %v, want the API server's", uid, got.Spec.Audiences)
		}
	}

	connect.SetConnected(false)
	for _, uid := range pods {
		got, err := tokens.GetServiceAccountToken("default", "sa", podTokenRequest(uid))
		if err != nil {
			t.Errorf("offline, %s: %v", uid, err)
			continue
		}
		if want := "token-" + string(uid); got.Status.Token != want {
			t.Errorf("offline, %s: token = %q, want %q", uid, got.Status.Token, want)
		}
	}
}

func TestStoreReplyOfOtherResources(t *testing.T) {
	const resource = "default/configmap/store-reply"
	m := &metaManager{metaService: dbclient.NewMetaService()}
	req := message.BuildMsg(modules.MetaGroup, "", modules.EdgedModuleName, resource, model.QueryOperation, nil)
	if err := m.storeReply(req, req.NewRespByMessage(req, `{"a":"b"}`)); err != nil {
		t.Fatal(err)
	}
	rows, err := m.metaService.QueryMeta("key", resource)
	if err != nil {
		t.Fatal(err)
	}
	if len(*rows) != 1 || (*rows)[0] != `{"a":"b"}` {
		t.Errorf("rows = %v, want the reply", *rows)
	}
}

// A refusal holds no token, so it must not become a row that no expiry ever removes.
func TestStoreReplySkipsTokenRefusal(t *testing.T) {
	m := &metaManager{metaService: dbclient.NewMetaService()}
	resource := "default/" + model.ResourceTypeServiceAccountToken + "/refused"
	req := message.BuildMsg(modules.MetaGroup, "", modules.EdgedModuleName, resource, model.QueryOperation, podTokenRequest("pod-refused"))
	refusal := apierrors.NewForbidden(authenticationv1.Resource("serviceaccounts/token"), "refused", nil)
	if err := m.storeReply(req, req.NewRespByMessage(req, refusal)); err != nil {
		t.Fatal(err)
	}
	rows, err := m.metaService.QueryMetaByKeyPrefix(`"refused"/`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("a refusal was stored: %v", rows)
	}
}
