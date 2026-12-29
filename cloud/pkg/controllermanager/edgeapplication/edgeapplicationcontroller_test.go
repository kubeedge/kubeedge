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
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1alpha1 "github.com/kubeedge/api/apis/apps/v1alpha1"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/constants"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/edgeapplication/overridemanager"
)

const secretValue = "c2VjcmV0"

// captureLogs collects the klog output, verbosity 4 included.
func captureLogs(t *testing.T) *bytes.Buffer {
	state := klog.CaptureState()
	t.Cleanup(state.Restore)
	klog.LogToStderr(false)
	var level klog.Level
	assert.NoError(t, level.Set("4"))
	buf := &bytes.Buffer{}
	klog.SetOutput(buf)
	return buf
}

func newSecret(annotations map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"namespace": "default", "name": "creds"},
		"data":       map[string]interface{}{"password": secretValue},
	}}
	obj.SetAnnotations(annotations)
	return obj
}

func TestSyncEdgeApplicationKeepsSecretsOutOfLogs(t *testing.T) {
	const lastApplied = constants.LastAppliedTemplateAnnotationKey
	refused := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "creds", field.ErrorList{
		field.Invalid(field.NewPath("data"), secretValue, "field is immutable")})
	const invalid = `Secret "creds" is invalid: [data: FieldValueInvalid]`
	cases := []struct {
		name            string
		existing        *unstructured.Unstructured
		serverSideApply bool
		want            string
	}{
		{name: "create", want: "failed to create the object default/creds of gvk /v1, Kind=Secret, " + invalid},
		{name: "update without annotation", existing: newSecret(nil), want: "failed to update object with template default/creds of gvk /v1, Kind=Secret, " + invalid},
		{name: "server-side apply", existing: newSecret(map[string]string{lastApplied: "{}"}), serverSideApply: true,
			want: "failed to update object with template, " + invalid},
		{name: "patch", existing: newSecret(map[string]string{lastApplied: "{}"}), want: "failed to patch object, " + invalid},
		{name: "bad last applied template", existing: newSecret(map[string]string{lastApplied: secretValue}),
			want: "cannot get merge patch, old json: 8 bytes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			assert.NoError(t, appsv1alpha1.AddToScheme(scheme))
			builder := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return refused },
				Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error { return refused },
				Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					return refused
				},
			})
			if c.existing != nil {
				builder = builder.WithObjects(c.existing)
			}
			ctl := &Controller{
				Client: builder.Build(),
				Serializer: json.NewSerializerWithOptions(json.DefaultMetaFactory, scheme, scheme,
					json.SerializerOptions{Yaml: true}),
				Overrider:          &overridemanager.OverrideManager{},
				UseServerSideApply: c.serverSideApply,
			}
			manifest, err := newSecret(nil).MarshalJSON()
			assert.NoError(t, err)
			edgeApp := &appsv1alpha1.EdgeApplication{}
			edgeApp.Namespace, edgeApp.Name = "default", "app"
			edgeApp.Spec.WorkloadTemplate.Manifests = []appsv1alpha1.Manifest{
				{RawExtension: runtime.RawExtension{Raw: manifest}},
				{RawExtension: runtime.RawExtension{Raw: []byte(`{"data":{"password":"` + secretValue + `"}}`)}},
			}

			logs := captureLogs(t)
			_, err = ctl.syncEdgeApplication(context.Background(), edgeApp)
			klog.Flush()

			assert.ErrorContains(t, err, "Object 'Kind' is missing")
			assert.NotContains(t, err.Error(), secretValue)
			assert.Contains(t, logs.String(), c.want)
			assert.Contains(t, logs.String(), "failed to decode manifest 1 of edgeapp default/app")
			assert.NotContains(t, logs.String(), secretValue)
		})
	}
}
