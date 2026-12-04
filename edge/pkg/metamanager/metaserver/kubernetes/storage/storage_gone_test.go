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

package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/endpoints/request"

	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/agent"
	metaserverconfig "github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/config"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator"
	fakeclient "github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator/fake"
	"github.com/kubeedge/kubeedge/pkg/metaserver"
)

// cloudAnswer is what the cloud's application center answers to a request.
type cloudAnswer int

const (
	cloudOK cloudAnswer = iota
	cloudNotFound
	cloudUnreachable
)

// goneTest runs REST against a fake cloud and a fake meta_v2 that holds stored, or nothing when
// stored is nil, and records the objects passed to DeleteGone.
type goneTest struct {
	answer  cloudAnswer
	stored  *unstructured.Unstructured
	removed []runtime.Object
	// recreated, if set, replaces the row while the request waits for the cloud, as a watch
	// storing an object recreated under the same name would.
	recreated *unstructured.Unstructured
}

func (g *goneTest) setUp(t *testing.T) (*REST, context.Context) {
	t.Helper()
	fake := fakeclient.Client{
		GetF: func(context.Context, string) (imitator.Resp, error) {
			if g.stored == nil {
				return imitator.Resp{}, fmt.Errorf("the server could not find the requested resource")
			}
			value, err := json.Marshal(g.stored.Object)
			if err != nil {
				t.Fatal(err)
			}
			return imitator.Resp{Kvs: &[]models.MetaV2{{Value: string(value)}}}, nil
		},
		InsertOrUpdateObjF: func(context.Context, runtime.Object) error { return nil },
		DeleteGoneF:        func(obj runtime.Object) { g.removed = append(g.removed, obj) },
	}
	patches := gomonkey.NewPatches()
	t.Cleanup(patches.Reset)
	patches.ApplyFunc(connect.IsConnected, func() bool { return true }).
		ApplyFunc(beehiveContext.SendSync, func(string, model.Message, time.Duration) (model.Message, error) {
			if g.recreated != nil {
				g.stored = g.recreated
			}
			app := metaserver.Application{Status: metaserver.Approved}
			switch g.answer {
			case cloudOK:
				app.RespBody = []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"default","uid":"uid-cm"}}`)
			case cloudNotFound:
				app.Status = metaserver.Rejected
				app.Error = *apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "settings")
			case cloudUnreachable:
				return model.Message{}, fmt.Errorf("timeout")
			}
			content, _ := json.Marshal(app)
			return model.Message{Content: content}, nil
		}).
		ApplyGlobalVar(&imitator.DefaultV2Client, fake).
		ApplyGlobalVar(&metaserverconfig.Config.NodeName, "edge-node")

	rest, err := NewREST()
	if err != nil {
		t.Fatal(err)
	}
	rest.Agent = &agent.Agent{Applications: sync.Map{}}
	resource := "configmaps"
	if g.stored != nil && g.stored.GetKind() == "Pod" {
		resource = "pods"
	}
	ctx := request.WithRequestInfo(context.TODO(), &request.RequestInfo{
		IsResourceRequest: true,
		APIPrefix:         "api",
		APIVersion:        "v1",
		Resource:          resource,
		Namespace:         "default",
		Name:              "settings",
	})
	return rest, ctx
}

func storedConfigMap() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetNamespace("default")
	obj.SetName("settings")
	obj.SetUID("uid-cm")
	obj.SetResourceVersion("10")
	return obj
}

// recreatedConfigMap is the ConfigMap recreated under the name of storedConfigMap.
func recreatedConfigMap() *unstructured.Unstructured {
	obj := storedConfigMap()
	obj.SetUID("uid-new")
	obj.SetResourceVersion("20")
	return obj
}

func storedPod(node string) *unstructured.Unstructured {
	obj := storedConfigMap()
	obj.SetKind("Pod")
	_ = unstructured.SetNestedField(obj.Object, node, "spec", "nodeName")
	return obj
}

// removedUID returns the UID of the one object passed to DeleteGone, or "" if there was none.
func (g *goneTest) removedUID(t *testing.T) string {
	t.Helper()
	switch len(g.removed) {
	case 0:
		return ""
	case 1:
		return string(g.removed[0].(*unstructured.Unstructured).GetUID())
	default:
		t.Fatalf("DeleteGone called %d times", len(g.removed))
		return ""
	}
}

// The cloud's NotFound removes the row and reaches the client; only an unreachable
// cloud falls back to the row.
func TestREST_GetGone(t *testing.T) {
	tests := []struct {
		name         string
		answer       cloudAnswer
		stored       *unstructured.Unstructured
		wantNotFound bool
		wantUID      string
		wantRemoved  string
		options      metav1.GetOptions
		recreated    *unstructured.Unstructured
	}{
		{name: "cloud has the object", answer: cloudOK, stored: storedConfigMap(), wantUID: "uid-cm"},
		{name: "cloud says not found", answer: cloudNotFound, stored: storedConfigMap(), wantNotFound: true, wantRemoved: "uid-cm"},
		{name: "cloud says not found, no row", answer: cloudNotFound, wantNotFound: true},
		{name: "cloud unreachable, row served", answer: cloudUnreachable, stored: storedConfigMap(), wantUID: "uid-cm"},
		{name: "cloud unreachable, no row", answer: cloudUnreachable, wantNotFound: true},
		{name: "this node's pod is left to the pod delete", answer: cloudNotFound, stored: storedPod("edge-node"), wantNotFound: true},
		{name: "another node's pod", answer: cloudNotFound, stored: storedPod("other-node"), wantNotFound: true, wantRemoved: "uid-cm"},
		{name: "row replaced while waiting for the cloud", answer: cloudNotFound, stored: storedConfigMap(), recreated: recreatedConfigMap(), wantNotFound: true, wantRemoved: "uid-cm"},
		{name: "not found in a watch cache keeps the row", answer: cloudNotFound, stored: storedConfigMap(), wantNotFound: true, options: metav1.GetOptions{ResourceVersion: "0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &goneTest{answer: tt.answer, stored: tt.stored, recreated: tt.recreated}
			rest, ctx := g.setUp(t)

			obj, err := rest.Get(ctx, "", &tt.options)

			if apierrors.IsNotFound(err) != tt.wantNotFound {
				t.Fatalf("Get() error = %v, want NotFound %v", err, tt.wantNotFound)
			}
			if !tt.wantNotFound {
				if err != nil {
					t.Fatalf("Get() error = %v", err)
				}
				if uid := obj.(*unstructured.Unstructured).GetUID(); string(uid) != tt.wantUID {
					t.Errorf("Get() returned uid %q, want %q", uid, tt.wantUID)
				}
			}
			if uid := g.removedUID(t); uid != tt.wantRemoved {
				t.Errorf("DeleteGone got uid %q, want %q", uid, tt.wantRemoved)
			}
		})
	}
}

// A delete through MetaServer removes the row once the object is gone in the cloud.
// While the cloud may still hold it (finalizers, graceful or foreground delete, dry run), the row
// stays for the watch or a later GET to settle.
func TestREST_DeleteGone(t *testing.T) {
	withFinalizer := storedConfigMap()
	withFinalizer.SetFinalizers([]string{"example.com/cleanup"})
	namespace := storedConfigMap()
	namespace.SetKind("Namespace")
	foreground := metav1.DeletePropagationForeground
	orphan := metav1.DeletePropagationOrphan
	background := metav1.DeletePropagationBackground
	noOrphan := false
	job := storedConfigMap()
	job.SetAPIVersion("batch/v1")
	job.SetKind("Job")
	rc := storedConfigMap()
	rc.SetKind("ReplicationController")

	tests := []struct {
		name        string
		answer      cloudAnswer
		stored      *unstructured.Unstructured
		options     metav1.DeleteOptions
		recreated   *unstructured.Unstructured
		wantErr     bool
		wantRemoved string
	}{
		{name: "deleted", answer: cloudOK, stored: storedConfigMap(), wantRemoved: "uid-cm"},
		{name: "deleted, no row", answer: cloudOK},
		{name: "deleted, row replaced while waiting for the cloud", answer: cloudOK, stored: storedConfigMap(), recreated: recreatedConfigMap(), wantRemoved: "uid-cm"},
		{name: "already gone in the cloud", answer: cloudNotFound, stored: storedConfigMap(), wantErr: true, wantRemoved: "uid-cm"},
		{name: "cloud unreachable", answer: cloudUnreachable, stored: storedConfigMap(), wantErr: true},
		{name: "finalizers", answer: cloudOK, stored: withFinalizer},
		{name: "namespace", answer: cloudOK, stored: namespace},
		{name: "pod", answer: cloudOK, stored: storedPod("other-node")},
		{name: "dry run", answer: cloudOK, stored: storedConfigMap(), options: metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}}},
		{name: "foreground", answer: cloudOK, stored: storedConfigMap(), options: metav1.DeleteOptions{PropagationPolicy: &foreground}},
		{name: "orphan", answer: cloudOK, stored: storedConfigMap(), options: metav1.DeleteOptions{PropagationPolicy: &orphan}},
		{name: "job orphans by default", answer: cloudOK, stored: job},
		{name: "replication controller orphans by default", answer: cloudOK, stored: rc},
		{name: "job, orphanDependents false", answer: cloudOK, stored: job, options: metav1.DeleteOptions{OrphanDependents: &noOrphan}, wantRemoved: "uid-cm"},
		{name: "job, background", answer: cloudOK, stored: job, options: metav1.DeleteOptions{PropagationPolicy: &background}, wantRemoved: "uid-cm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := &goneTest{answer: tt.answer, stored: tt.stored, recreated: tt.recreated}
			rest, ctx := g.setUp(t)

			_, _, err := rest.Delete(ctx, "", nil, &tt.options)

			if (err != nil) != tt.wantErr {
				t.Fatalf("Delete() error = %v, wantErr %v", err, tt.wantErr)
			}
			if uid := g.removedUID(t); uid != tt.wantRemoved {
				t.Errorf("DeleteGone got uid %q, want %q", uid, tt.wantRemoved)
			}
		})
	}
}
