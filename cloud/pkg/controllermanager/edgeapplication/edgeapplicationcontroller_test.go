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

package edgeapplication

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/pointer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	appsv1alpha1 "github.com/kubeedge/api/apis/apps/v1alpha1"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/constants"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/overridemanager"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/utils"
)

type noopStatusManager struct{}

func (noopStatusManager) WatchStatus(utils.ResourceInfo) error            { return nil }
func (noopStatusManager) CancelWatch(utils.ResourceInfo) error            { return nil }
func (noopStatusManager) SetReconcileTriggerChan(chan event.GenericEvent) {}
func (noopStatusManager) Start() error                                    { return nil }

type noopOverrider struct{}

func (noopOverrider) ApplyOverrides(*unstructured.Unstructured, overridemanager.OverriderInfo) error {
	return nil
}

func TestSyncEdgeApplicationKeepsAnnotationWhenDeleteFails(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, appsv1alpha1.AddToScheme(scheme))

	cm0 := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cm-0"}}
	cm1 := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cm-1"}}
	cm2 := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cm-2"}}

	lastContained := []utils.ResourceInfo{
		{Ordinal: 0, Version: "v1", Kind: "ConfigMap", Namespace: "default", Name: "cm-0"},
		{Ordinal: 1, Version: "v1", Kind: "ConfigMap", Namespace: "default", Name: "cm-1"},
		{Ordinal: 2, Version: "v1", Kind: "ConfigMap", Namespace: "default", Name: "cm-2"},
	}
	annoBytes, err := json.Marshal(lastContained)
	require.NoError(t, err)

	edgeApp := &appsv1alpha1.EdgeApplication{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "test-edgeapp",
			Annotations: map[string]string{
				constants.LastContainedResourcesAnnotationKey: string(annoBytes),
			},
		},
		Spec: appsv1alpha1.EdgeApplicationSpec{
			WorkloadTemplate: appsv1alpha1.ResourceTemplate{
				Manifests: []appsv1alpha1.Manifest{
					{
						RawExtension: runtime.RawExtension{
							Raw: []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"namespace":"default","name":"cm-0"}}`),
						},
					},
				},
			},
		},
	}

	failCM1Once := true
	cli := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(edgeApp).
		WithObjects(edgeApp, cm0, cm1, cm2).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if failCM1Once && obj.GetName() == "cm-1" {
					failCM1Once = false
					return apierrors.NewInternalError(errors.New("temporary failure"))
				}
				return cl.Delete(ctx, obj, opts...)
			},
		}).Build()

	c := &Controller{
		Client:        cli,
		Serializer:    unstructured.UnstructuredJSONScheme,
		Overrider:     noopOverrider{},
		StatusManager: noopStatusManager{},
	}

	// First reconcile hits a transient 500 deleting cm-1; it must keep the annotation so retry deletes cm-1 and cm-2.
	_, err = c.syncEdgeApplication(context.Background(), edgeApp.DeepCopy())
	require.Error(t, err)

	gotApp := &appsv1alpha1.EdgeApplication{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(edgeApp), gotApp))
	assert.Equal(t, string(annoBytes), gotApp.Annotations[constants.LastContainedResourcesAnnotationKey])

	// Second reconcile retries and deletes both cm-1 and cm-2, leaving only cm-0.
	_, err = c.syncEdgeApplication(context.Background(), gotApp.DeepCopy())
	require.NoError(t, err)

	assert.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(cm0), &corev1.ConfigMap{}))
	assert.True(t, apierrors.IsNotFound(cli.Get(context.Background(), client.ObjectKeyFromObject(cm1), &corev1.ConfigMap{})))
	assert.True(t, apierrors.IsNotFound(cli.Get(context.Background(), client.ObjectKeyFromObject(cm2), &corev1.ConfigMap{})))
}

func TestRemoveResource(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))

	info := utils.ResourceInfo{
		Version:   "v1",
		Kind:      "ConfigMap",
		Namespace: "default",
		Name:      "test-cm",
	}

	t.Run("already deleted object returns nil", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).Build()
		c := &Controller{Client: cli}

		err := c.removeResource(context.Background(), info)
		assert.NoError(t, err)
	})

	t.Run("existing object is deleted", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "test-cm",
			},
		}
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()
		c := &Controller{Client: cli}

		err := c.removeResource(context.Background(), info)
		require.NoError(t, err)

		got := &corev1.ConfigMap{}
		err = cli.Get(context.Background(), client.ObjectKeyFromObject(cm), got)
		assert.True(t, apierrors.IsNotFound(err))
	})

	t.Run("get error other than NotFound is returned", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, client client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				return apierrors.NewInternalError(errors.New("apiserver unavailable"))
			},
		}).Build()
		c := &Controller{Client: cli}

		err := c.removeResource(context.Background(), info)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get obj")
	})

	t.Run("delete error other than NotFound is returned", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "test-cm",
			},
		}
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "test-cm", errors.New("forbidden"))
			},
		}).Build()
		c := &Controller{Client: cli}

		err := c.removeResource(context.Background(), info)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete obj")
	})

	t.Run("delete NotFound is ignored", func(t *testing.T) {
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "default",
				Name:      "test-cm",
			},
		}
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, client client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				return apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "test-cm")
			},
		}).Build()
		c := &Controller{Client: cli}

		err := c.removeResource(context.Background(), info)
		assert.NoError(t, err)
	})
}

func TestSetOwnerReference(t *testing.T) {
	edgeApp := &appsv1alpha1.EdgeApplication{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps.kubeedge.io/v1alpha1",
			Kind:       "EdgeApplication",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: "my-edgeapp",
			UID:  "new-uid",
		},
	}

	t.Run("handles existing OwnerReference with nil Controller without panicking", func(t *testing.T) {
		obj := &unstructured.Unstructured{}
		obj.SetOwnerReferences([]metav1.OwnerReference{
			{
				APIVersion: "apps.kubeedge.io/v1alpha1",
				Kind:       "EdgeApplication",
				Name:       "non-controller-owner",
				UID:        "other-uid",
				Controller: nil,
			},
		})

		require.NotPanics(t, func() {
			setOwnerReference(obj, edgeApp)
		})

		refs := obj.GetOwnerReferences()
		require.Len(t, refs, 2)
		assert.Equal(t, "non-controller-owner", refs[0].Name)
		assert.Nil(t, refs[0].Controller)
		assert.Equal(t, "my-edgeapp", refs[1].Name)
		assert.Equal(t, edgeApp.UID, refs[1].UID)
		require.NotNil(t, refs[1].Controller)
		assert.True(t, *refs[1].Controller)
	})

	t.Run("updates existing controller OwnerReference", func(t *testing.T) {
		obj := &unstructured.Unstructured{}
		obj.SetOwnerReferences([]metav1.OwnerReference{
			{
				APIVersion: "apps.kubeedge.io/v1alpha1",
				Kind:       "EdgeApplication",
				Name:       "old-edgeapp",
				UID:        "old-uid",
				Controller: pointer.Bool(true),
			},
		})

		setOwnerReference(obj, edgeApp)

		refs := obj.GetOwnerReferences()
		require.Len(t, refs, 1)
		assert.Equal(t, "my-edgeapp", refs[0].Name)
		assert.Equal(t, edgeApp.UID, refs[0].UID)
		require.NotNil(t, refs[0].Controller)
		assert.True(t, *refs[0].Controller)
	})

	t.Run("adds OwnerReference when none exist", func(t *testing.T) {
		obj := &unstructured.Unstructured{}
		setOwnerReference(obj, edgeApp)

		refs := obj.GetOwnerReferences()
		require.Len(t, refs, 1)
		assert.Equal(t, "my-edgeapp", refs[0].Name)
		require.NotNil(t, refs[0].Controller)
		assert.True(t, *refs[0].Controller)
	})
}
