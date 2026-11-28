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

package util

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestCloudcorePodDetection(t *testing.T) {
	pod := func(names ...string) corev1.Pod {
		result := corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: names[0] + "-pod",
				Labels: map[string]string{
					"kubeedge": names[0],
				},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
		for _, name := range names {
			result.Spec.Containers = append(result.Spec.Containers, corev1.Container{Name: name})
		}
		return result
	}
	customLabels := pod(KubeCloudBinaryName)
	customLabels.Labels = map[string]string{"app": "custom-control-plane"}
	pending := pod(KubeCloudBinaryName)
	pending.Status.Phase = corev1.PodPending

	tests := []struct {
		name       string
		pods       []corev1.Pod
		statusCode int
		want       bool
	}{
		{name: "empty namespace"},
		{name: "only MQTT", pods: []corev1.Pod{pod("mosquitto")}},
		{name: "only admission and iptables", pods: []corev1.Pod{pod("admission"), pod("iptables-manager")}},
		{name: "cloudcore", pods: []corev1.Pod{pod(KubeCloudBinaryName)}, want: true},
		{name: "cloudcore among unrelated pods", pods: []corev1.Pod{pod("mosquitto"), pod(KubeCloudBinaryName)}, want: true},
		{name: "cloudcore is not the first container", pods: []corev1.Pod{pod("proxy", KubeCloudBinaryName)}, want: true},
		{name: "cloudcore with custom labels", pods: []corev1.Pod{customLabels}, want: true},
		{name: "pending cloudcore still identifies the component", pods: []corev1.Pod{pending}, want: true},
		{name: "pod list forbidden", statusCode: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/kubeedge/pods" {
					t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tt.statusCode != 0 {
					http.Error(w, "forbidden", tt.statusCode)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				err := json.NewEncoder(w).Encode(&corev1.PodList{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
					Items:    tt.pods,
				})
				if err != nil {
					t.Errorf("encode pod list: %v", err)
				}
			}))
			defer server.Close()

			configFile := filepath.Join(t.TempDir(), "kubeconfig")
			config := clientcmdapi.Config{
				Clusters: map[string]*clientcmdapi.Cluster{
					"test": {Server: server.URL},
				},
				Contexts: map[string]*clientcmdapi.Context{
					"test": {Cluster: "test"},
				},
				CurrentContext: "test",
			}
			require.NoError(t, clientcmd.WriteToFile(config, configFile))

			got, err := IsCloudcoreContainerRunning("kubeedge", configFile)
			if tt.statusCode != 0 {
				require.ErrorContains(t, err, "failed to query pods")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.want, got)
		})
	}
}
