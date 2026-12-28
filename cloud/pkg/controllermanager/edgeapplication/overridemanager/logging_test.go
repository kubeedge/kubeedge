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

package overridemanager

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"

	"github.com/kubeedge/api/apis/apps/v1alpha1"
)

func TestOverridersKeepContainerValuesOutOfLogs(t *testing.T) {
	const secretValue = "s3cr3t"
	state := klog.CaptureState()
	t.Cleanup(state.Restore)
	klog.LogToStderr(false)
	var level klog.Level
	assert.NoError(t, level.Set("4"))
	logs := &bytes.Buffer{}
	klog.SetOutput(logs)

	command := v1alpha1.CommandArgsOverrider{ContainerName: "c", Operator: v1alpha1.OverriderOpAdd, Value: []string{secretValue}}
	info := OverriderInfo{Overriders: &v1alpha1.Overriders{
		EnvOverriders: []v1alpha1.EnvOverrider{{ContainerName: "c", Operator: v1alpha1.OverriderOpAdd,
			Value: []corev1.EnvVar{{Name: "NEW", Value: secretValue}}}},
		CommandOverriders: []v1alpha1.CommandArgsOverrider{command},
		ArgsOverriders:    []v1alpha1.CommandArgsOverrider{command},
		ResourcesOverriders: []v1alpha1.ResourcesOverrider{{ContainerName: "c", Value: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}}},
	}}
	env := []interface{}{map[string]interface{}{"name": "OLD", "value": secretValue}}
	newPod := func(containers interface{}) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1", "kind": "Pod", "spec": map[string]interface{}{"containers": containers},
		}}
	}

	for _, o := range []Overrider{&EnvOverrider{}, &CommandOverrider{}, &ArgsOverrider{}, &ResourcesOverrider{}} {
		logs.Reset()
		pod := newPod([]interface{}{map[string]interface{}{"name": "c", "env": env,
			"resources": map[string]interface{}{"limits": map[string]interface{}{"cpu": "2"}}}})
		assert.NoError(t, o.ApplyOverrides(pod, info))
		klog.Flush()
		assert.Contains(t, logs.String(), "/spec/containers/0/")
		assert.NotContains(t, logs.String(), secretValue)

		// containers is not a list
		err := o.ApplyOverrides(newPod(map[string]interface{}{"env": env}), info)
		assert.ErrorContains(t, err, "not a list of containers")
		assert.NotContains(t, err.Error(), secretValue)
	}

	// valueFrom is malformed
	err := (&EnvOverrider{}).ApplyOverrides(newPod([]interface{}{map[string]interface{}{"name": "c", "env": []interface{}{
		map[string]interface{}{"name": "BAD", "valueFrom": map[string]interface{}{"secretKeyRef": secretValue}},
	}}}), info)
	assert.EqualError(t, err, "invalid valueFrom of env BAD")
}
