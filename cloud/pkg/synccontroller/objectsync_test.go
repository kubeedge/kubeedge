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

package synccontroller

import (
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/tools/cache"

	"github.com/kubeedge/api/apis/reliablesyncs/v1alpha1"
	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	tf "github.com/kubeedge/kubeedge/cloud/pkg/cloudhub/common/testing"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/client"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/informers"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/messagelayer"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/modules"
)

func TestCompareResourceVersion(t *testing.T) {
	tests := []struct {
		name       string
		testNumber []string
		want       int
	}{
		{
			name:       "test greater than",
			testNumber: []string{"123", "124"},
			want:       -1,
		},
		{
			name:       "test less than",
			testNumber: []string{"124", "123"},
			want:       1,
		},
		{
			name:       "test equal",
			testNumber: []string{"123", "123"},
			want:       0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CompareResourceVersion(tt.testNumber[0], tt.testNumber[1])
			if !reflect.DeepEqual(tt.want, got) {
				t.Errorf("CompareResourceVersion() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetObjectResourceVersion(t *testing.T) {
	tests := []struct {
		name string
		obj  *v1.ObjectMeta
		want string
	}{
		{
			name: "new full object",
			obj:  newK8sObjectMeta("test", "test", "123"),
			want: "123",
		},
		{
			name: "new nil objcet",
			obj:  nil,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			if tt.obj == nil {
				got = GetObjectResourceVersion(nil)
			} else {
				got = GetObjectResourceVersion(tt.obj)
			}
			if !reflect.DeepEqual(tt.want, got) {
				t.Errorf("GetObjectResourceVersion() = %v, want %v", got, tt.want)
			}
		})
	}
}

func newK8sObjectMeta(name, namespace, resourceVersion string) *v1.ObjectMeta {
	return &v1.ObjectMeta{
		Name:            name,
		Namespace:       namespace,
		ResourceVersion: resourceVersion,
	}
}

func TestGCOrphanedObjectSync(t *testing.T) {
	resource, _ := messagelayer.BuildResource(tf.TestNodeID, tf.TestNamespace, "pod", tf.TestPodName)
	tests := []struct {
		name             string
		ExpectedResource string
		ObjectSyncs      *v1alpha1.ObjectSync
	}{
		{
			name:             "test gcOrphanedObjectSyncs",
			ObjectSyncs:      tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			ExpectedResource: resource,
		},
	}
	cloudHub := &common.ModuleInfo{
		ModuleName: modules.CloudHubModuleName,
		ModuleType: common.MsgCtxTypeChannel,
	}
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(cloudHub)
	beehiveContext.AddModuleGroup(modules.CloudHubModuleName, modules.CloudHubModuleGroup)
	client.DefaultGetRestMapper = func() (mapper meta.RESTMapper, err error) { return nil, nil }

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testController := newSyncController(true)
			go testController.gcOrphanedObjectSync(tt.ObjectSyncs)
			message, _ := beehiveContext.Receive(modules.CloudHubModuleName)
			if !reflect.DeepEqual(message.GetResource(), tt.ExpectedResource) {
				t.Errorf("gcOrphanedObjectSync() = %v, want %v", message.GetResource(), tt.ExpectedResource)
			}
		})
	}
}

func TestSendEvents(t *testing.T) {
	tests := []struct {
		name              string
		ExpectedOperation string
		ObjectSyncs       *v1alpha1.ObjectSync
	}{
		{
			name:              "test sendEvents",
			ObjectSyncs:       tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			ExpectedOperation: model.UpdateOperation,
		},
	}
	cloudHub := &common.ModuleInfo{
		ModuleName: modules.CloudHubModuleName,
		ModuleType: common.MsgCtxTypeChannel,
	}
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(cloudHub)
	beehiveContext.AddModuleGroup(modules.CloudHubModuleName, modules.CloudHubModuleGroup)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := tt.ObjectSyncs.DeepCopy()
			go sendEvents(tf.TestNodeID, tt.ObjectSyncs, "pod", "2", tmp)
			message, _ := beehiveContext.Receive(modules.CloudHubModuleName)
			if !reflect.DeepEqual(message.GetOperation(), tt.ExpectedOperation) {
				t.Errorf("sendEvents() = %v, want %v", message.GetResource(), tt.ExpectedOperation)
			}
		})
	}
}

// TestSendEventsSetsTypeMeta checks that an object from the informer cache,
// which has an empty TypeMeta, is sent with the apiVersion/kind of its
// ObjectSync, and that the cached object itself is not modified.
func TestSendEventsSetsTypeMeta(t *testing.T) {
	cloudHub := &common.ModuleInfo{
		ModuleName: modules.CloudHubModuleName,
		ModuleType: common.MsgCtxTypeChannel,
	}
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(cloudHub)
	beehiveContext.AddModuleGroup(modules.CloudHubModuleName, modules.CloudHubModuleGroup)

	cached := &corev1.Endpoints{
		ObjectMeta: v1.ObjectMeta{
			Name:            "websvc",
			Namespace:       tf.TestNamespace,
			UID:             "ep-uid",
			ResourceVersion: "2",
		},
		Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "192.0.2.10"}}}},
	}
	sync := tf.NewObjectSync(cached, "Endpoints")
	sync.Status.ObjectResourceVersion = "1"

	go sendEvents(tf.TestNodeID, sync, "endpoints", "2", cached)
	message, err := beehiveContext.Receive(modules.CloudHubModuleName)
	if err != nil {
		t.Fatalf("Receive() error = %v", err)
	}
	if message.GetOperation() != model.UpdateOperation {
		t.Errorf("operation = %v, want %v", message.GetOperation(), model.UpdateOperation)
	}
	sent, ok := message.GetContent().(*corev1.Endpoints)
	if !ok {
		t.Fatalf("message content is %T, want *corev1.Endpoints", message.GetContent())
	}
	wantGVK := schema.GroupVersionKind{Version: "v1", Kind: "Endpoints"}
	if got := sent.GroupVersionKind(); got != wantGVK {
		t.Errorf("sent GVK = %v, want %v", got, wantGVK)
	}
	if !reflect.DeepEqual(sent.Subsets, cached.Subsets) {
		t.Errorf("sent subsets = %v, want %v", sent.Subsets, cached.Subsets)
	}
	if got := cached.GroupVersionKind(); !got.Empty() {
		t.Errorf("cached object was modified, GVK = %v", got)
	}
}

func TestWithTypeMeta(t *testing.T) {
	sync := &v1alpha1.ObjectSync{
		Spec: v1alpha1.ObjectSyncSpec{ObjectAPIVersion: "apps/v1", ObjectKind: "Deployment"},
	}
	t.Run("empty TypeMeta is filled on a copy", func(t *testing.T) {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
		ret := withTypeMeta(obj, sync).(runtime.Object)
		want := schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}
		if got := ret.GetObjectKind().GroupVersionKind(); got != want {
			t.Errorf("GVK = %v, want %v", got, want)
		}
		if obj.GetKind() != "" {
			t.Errorf("input object was modified: %v", obj.Object)
		}
	})
	t.Run("existing TypeMeta is kept", func(t *testing.T) {
		obj := newUnstructured("v1", "Pod", "ns", "name")
		if ret := withTypeMeta(obj, sync); ret != interface{}(obj) {
			t.Errorf("withTypeMeta() returned a new object for an object that has a kind")
		}
	})
	t.Run("ObjectSync without kind", func(t *testing.T) {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
		if ret := withTypeMeta(obj, &v1alpha1.ObjectSync{}); ret != interface{}(obj) {
			t.Errorf("withTypeMeta() returned a new object for an ObjectSync without kind")
		}
	})
	t.Run("invalid apiVersion", func(t *testing.T) {
		bad := sync.DeepCopy()
		bad.Spec.ObjectAPIVersion = "a/b/c"
		obj := &unstructured.Unstructured{Object: map[string]interface{}{}}
		if ret := withTypeMeta(obj, bad); ret != interface{}(obj) {
			t.Errorf("withTypeMeta() returned a new object for an invalid apiVersion")
		}
	})
	t.Run("not a runtime.Object", func(t *testing.T) {
		if ret := withTypeMeta("foo", sync); ret != "foo" {
			t.Errorf("withTypeMeta() = %v, want foo", ret)
		}
	})
}

func newUnstructured(apiVersion, kind, namespace, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": apiVersion,
			"kind":       kind,
			"metadata": map[string]interface{}{
				"namespace": namespace,
				"name":      name,
			},
		},
	}
}

var podGVR = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"}

func TestManageObjectSync(t *testing.T) {
	tests := []struct {
		name              string
		ExpectedOperation string
		ObjectSyncs       *v1alpha1.ObjectSync
	}{
		{
			name:              "test manageObjectSyncs delete",
			ObjectSyncs:       tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "2"), "Pod"),
			ExpectedOperation: model.DeleteOperation,
		},
		{
			name:              "test manageObjectSyncs update",
			ObjectSyncs:       tf.NewObjectSync(tf.NewTestPodResource(tf.TestPodName, tf.TestPodUID, "1"), "Pod"),
			ExpectedOperation: model.UpdateOperation,
		},
	}

	cloudHub := &common.ModuleInfo{
		ModuleName: modules.CloudHubModuleName,
		ModuleType: common.MsgCtxTypeChannel,
	}
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(cloudHub)
	beehiveContext.AddModuleGroup(modules.CloudHubModuleName, modules.CloudHubModuleGroup)

	client.DefaultGetRestMapper = func() (mapper meta.RESTMapper, err error) { return nil, nil }

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testController := newSyncController(true)
			testController.informerManager = informers.NewFakeInformerManager()
			newDynamicClient := fake.NewSimpleDynamicClient(runtime.NewScheme())
			testController.kubeclient = newDynamicClient
			err := testController.informerManager.GetKubeEdgeInformerFactory().Reliablesyncs().V1alpha1().ObjectSyncs().Informer().GetIndexer().Add(tt.ObjectSyncs)
			if err != nil {
				t.Errorf("add objectSync failed: %v", err)
			}
			testController.objectSyncLister = testController.informerManager.GetKubeEdgeInformerFactory().Reliablesyncs().V1alpha1().ObjectSyncs().Lister()

			if tt.ExpectedOperation == model.UpdateOperation {
				testPod := &corev1.Pod{
					TypeMeta:   v1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
					ObjectMeta: v1.ObjectMeta{Name: tf.TestPodName, Namespace: tf.TestNamespace, UID: tf.TestPodUID, ResourceVersion: "2"},
				}

				podInformerPair, _ := testController.informerManager.GetInformerPair(podGVR)
				err := podInformerPair.Informer.GetStore().Add(testPod)
				if err != nil {
					t.Errorf("create pod failed: %v", err)
				}
				t.Logf("create pod success: %v", testPod)
			}

			go testController.reconcileObjectSyncs()
			message, _ := beehiveContext.Receive(modules.CloudHubModuleName)
			if !reflect.DeepEqual(message.GetOperation(), tt.ExpectedOperation) {
				t.Errorf("manageObjectSyncs() = %v, want %v", message.GetOperation(), tt.ExpectedOperation)
			}
		})
	}
}

// TestReconcileObjectSyncResolvesResource checks that the lister of the object
// recorded in a namespaced ObjectSync is looked up with the resource served by
// the API server, which the string rules get wrong for kinds like Gateway.
func TestReconcileObjectSyncResolvesResource(t *testing.T) {
	newSync := func(kind, apiVersion string) *v1alpha1.ObjectSync {
		return &v1alpha1.ObjectSync{
			ObjectMeta: v1.ObjectMeta{Name: "node1.12345", Namespace: "default"},
			Spec: v1alpha1.ObjectSyncSpec{
				ObjectName:       "test-object",
				ObjectKind:       kind,
				ObjectAPIVersion: apiVersion,
			},
			Status: v1alpha1.ObjectSyncStatus{ObjectResourceVersion: "500"},
		}
	}
	tests := []struct {
		name        string
		sync        *v1alpha1.ObjectSync
		resourceFor func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error)
		expectedGVR schema.GroupVersionResource
	}{
		{
			name: "resource served by the API server",
			sync: newSync("Gateway", "networking.istio.io/v1alpha3"),
			resourceFor: func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
				return gvk.GroupVersion().WithResource("gateways"), nil
			},
			expectedGVR: schema.GroupVersionResource{Group: "networking.istio.io", Version: "v1alpha3", Resource: "gateways"},
		},
		{
			name: "fall back to the local mapping when the API server does not know the kind",
			sync: newSync("ConfigMap", "v1"),
			resourceFor: func(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
				return schema.GroupVersionResource{}, errors.New("no matches for kind")
			},
			expectedGVR: schema.GroupVersionResource{Version: "v1", Resource: "configmaps"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var listerGVR schema.GroupVersionResource
			ctrl := &SyncController{
				informerManager: MockInformerManager{
					getListerMockFunc: func(gvr schema.GroupVersionResource) (cache.GenericLister, error) {
						listerGVR = gvr
						return nil, errors.New("stop here")
					},
					resourceForMockFunc: tt.resourceFor,
				},
			}
			ctrl.reconcileObjectSync(tt.sync)
			if listerGVR != tt.expectedGVR {
				t.Errorf("lister requested for %v, want %v", listerGVR, tt.expectedGVR)
			}
		})
	}
}
