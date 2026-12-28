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

	appsv1alpha1 "github.com/kubeedge/api/apis/apps/v1alpha1"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/utils"
)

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
