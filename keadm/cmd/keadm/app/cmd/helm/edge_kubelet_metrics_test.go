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

package helm

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/kubeedge/kubeedge/common/constants"
	kecharts "github.com/kubeedge/kubeedge/manifests"
)

func renderCloudCoreChart(t *testing.T, vals map[string]interface{}, filter TemplateFilterFunc) (string, error) {
	t.Helper()
	renderer := NewGenericRenderer(kecharts.FS, "charts/cloudcore", "cloudcore", "kubeedge", vals, true)
	require.NoError(t, renderer.LoadChart())
	if filter != nil {
		return renderer.RenderManifestFiltered(filter)
	}
	return renderer.RenderManifest()
}

func parseRenderedDocs(t *testing.T, manifest string) []map[string]interface{} {
	t.Helper()
	var docs []map[string]interface{}
	for _, raw := range strings.Split(manifest, "\n---\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "---" {
			continue
		}
		var doc map[string]interface{}
		require.NoError(t, yaml.Unmarshal([]byte(trimmed), &doc), "invalid YAML document:\n%s", trimmed)
		if len(doc) == 0 {
			continue
		}
		docs = append(docs, doc)
	}
	return docs
}

func findDoc(docs []map[string]interface{}, kind, name string) map[string]interface{} {
	for _, doc := range docs {
		if doc["kind"] != kind {
			continue
		}
		meta, ok := doc["metadata"].(map[string]interface{})
		if ok && meta["name"] == name {
			return doc
		}
	}
	return nil
}

func TestEdgeKubeletMetricsDisabledByDefault(t *testing.T) {
	cases := []struct {
		name string
		vals map[string]interface{}
	}{
		{
			name: "default values",
			vals: map[string]interface{}{},
		},
		{
			name: "explicitly disabled with endpoints configured",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable": false,
					"endpoints": []interface{}{
						map[string]interface{}{"ip": "10.0.0.10", "nodeName": "edge-node-1"},
					},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest, err := renderCloudCoreChart(t, tc.vals, nil)
			require.NoError(t, err)

			docs := parseRenderedDocs(t, manifest)
			assert.Nil(t, findDoc(docs, "Service", "edge-kubelet-cadvisor"))
			assert.Nil(t, findDoc(docs, "Endpoints", "edge-kubelet-cadvisor"))
			assert.Nil(t, findDoc(docs, "ServiceMonitor", "edge-kubelet-cadvisor"))
		})
	}
}

func TestEdgeKubeletMetricsEnabledWithoutEndpoints(t *testing.T) {
	vals := map[string]interface{}{
		"edgeKubeletMetrics": map[string]interface{}{
			"enable": true,
		},
	}

	manifest, err := renderCloudCoreChart(t, vals, nil)
	require.NoError(t, err)

	docs := parseRenderedDocs(t, manifest)
	svc := findDoc(docs, "Service", "edge-kubelet-cadvisor")
	require.NotNil(t, svc)
	assert.Nil(t, findDoc(docs, "Endpoints", "edge-kubelet-cadvisor"))

	svcMeta := svc["metadata"].(map[string]interface{})
	_, hasExplicitNS := svcMeta["namespace"]
	assert.False(t, hasExplicitNS)
	assert.Equal(t, map[string]interface{}{
		"app.kubernetes.io/name": "kubelet",
		"k8s-app":                "kubelet",
		"kubeedge":               "edge-kubelet-cadvisor",
	}, svcMeta["labels"])

	svcSpec := svc["spec"].(map[string]interface{})
	assert.Equal(t, "None", svcSpec["clusterIP"])
	ports := svcSpec["ports"].([]interface{})
	require.Len(t, ports, 1)
	port := ports[0].(map[string]interface{})
	assert.Equal(t, "http-metrics", port["name"])
	assert.Equal(t, float64(constants.ServerPort), port["port"])
	assert.Equal(t, float64(constants.ServerPort), port["targetPort"])
	assert.Equal(t, "TCP", port["protocol"])

	sm := findDoc(docs, "ServiceMonitor", "edge-kubelet-cadvisor")
	require.NotNil(t, sm)
	assert.Equal(t, "monitoring.coreos.com/v1", sm["apiVersion"])

	smMeta := sm["metadata"].(map[string]interface{})
	_, hasSMExplicitNS := smMeta["namespace"]
	assert.False(t, hasSMExplicitNS)
	_, hasSMLabels := smMeta["labels"]
	assert.False(t, hasSMLabels)

	smSpec := sm["spec"].(map[string]interface{})
	assert.Equal(t, "k8s-app", smSpec["jobLabel"])
	assert.Equal(t, map[string]interface{}{
		"matchNames": []interface{}{"kubeedge"},
	}, smSpec["namespaceSelector"])
	assert.Equal(t, map[string]interface{}{
		"matchLabels": map[string]interface{}{
			"app.kubernetes.io/name": "kubelet",
			"k8s-app":                "kubelet",
			"kubeedge":               "edge-kubelet-cadvisor",
		},
	}, smSpec["selector"])

	endpoints := smSpec["endpoints"].([]interface{})
	require.Len(t, endpoints, 1)
	ep := endpoints[0].(map[string]interface{})
	assert.Equal(t, "http-metrics", ep["port"])
	assert.Equal(t, "http", ep["scheme"])
	assert.Equal(t, "/metrics/cadvisor", ep["path"])
	assert.Equal(t, "30s", ep["interval"])
	assert.Equal(t, true, ep["honorLabels"])
}

func TestEdgeKubeletMetricsEnabledWithEndpointsAndOverrides(t *testing.T) {
	vals := map[string]interface{}{
		"edgeKubeletMetrics": map[string]interface{}{
			"enable":      true,
			"serviceName": "custom-edge-cadvisor",
			"namespace":   "monitoring",
			"portName":    "cadvisor-http",
			"port":        10351,
			"scheme":      "https",
			"path":        "/metrics",
			"endpoints": []interface{}{
				map[string]interface{}{"ip": "10.10.0.1", "nodeName": "edge-1"},
				map[string]interface{}{"ip": "10.10.0.2"},
			},
			"serviceMonitor": map[string]interface{}{
				"namespace":   "observability",
				"labels":      map[string]interface{}{"release": "prometheus"},
				"jobLabel":    "kubeedge",
				"interval":    "15s",
				"honorLabels": false,
			},
		},
	}

	manifest, err := renderCloudCoreChart(t, vals, nil)
	require.NoError(t, err)

	docs := parseRenderedDocs(t, manifest)

	svc := findDoc(docs, "Service", "custom-edge-cadvisor")
	require.NotNil(t, svc)
	assert.Equal(t, "monitoring", svc["metadata"].(map[string]interface{})["namespace"])

	epObj := findDoc(docs, "Endpoints", "custom-edge-cadvisor")
	require.NotNil(t, epObj)
	epMeta := epObj["metadata"].(map[string]interface{})
	assert.Equal(t, "monitoring", epMeta["namespace"])
	assert.Equal(t, svc["metadata"].(map[string]interface{})["labels"], epMeta["labels"])

	subsets := epObj["subsets"].([]interface{})
	require.Len(t, subsets, 1)
	subset := subsets[0].(map[string]interface{})
	assert.Equal(t, []interface{}{
		map[string]interface{}{"ip": "10.10.0.1", "nodeName": "edge-1"},
		map[string]interface{}{"ip": "10.10.0.2"},
	}, subset["addresses"])
	assert.Equal(t, []interface{}{
		map[string]interface{}{
			"name":     "cadvisor-http",
			"port":     float64(10351),
			"protocol": "TCP",
		},
	}, subset["ports"])

	sm := findDoc(docs, "ServiceMonitor", "custom-edge-cadvisor")
	require.NotNil(t, sm)
	smMeta := sm["metadata"].(map[string]interface{})
	assert.Equal(t, "observability", smMeta["namespace"])
	assert.Equal(t, map[string]interface{}{"release": "prometheus"}, smMeta["labels"])

	smSpec := sm["spec"].(map[string]interface{})
	assert.Equal(t, "kubeedge", smSpec["jobLabel"])
	assert.Equal(t, map[string]interface{}{
		"matchNames": []interface{}{"monitoring"},
	}, smSpec["namespaceSelector"])

	scrapeEndpoint := smSpec["endpoints"].([]interface{})[0].(map[string]interface{})
	assert.Equal(t, "cadvisor-http", scrapeEndpoint["port"])
	assert.Equal(t, "https", scrapeEndpoint["scheme"])
	assert.Equal(t, "/metrics", scrapeEndpoint["path"])
	assert.Equal(t, "15s", scrapeEndpoint["interval"])
	assert.Equal(t, false, scrapeEndpoint["honorLabels"])
}

func TestEdgeKubeletMetricsValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		vals    map[string]interface{}
		filter  TemplateFilterFunc
		wantErr string
	}{
		{
			name: "port zero",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{"enable": true, "port": 0},
			},
			wantErr: "edgeKubeletMetrics.port must be between 1 and 65535",
		},
		{
			name: "port above max",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{"enable": true, "port": 65536},
			},
			wantErr: "edgeKubeletMetrics.port must be between 1 and 65535",
		},
		{
			name: "port non-numeric",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{"enable": true, "port": "invalid"},
			},
			wantErr: "edgeKubeletMetrics.port must be between 1 and 65535",
		},
		{
			name: "invalid scheme",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{"enable": true, "scheme": "ftp"},
			},
			wantErr: "edgeKubeletMetrics.scheme must be http or https",
		},
		{
			name: "empty labels",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable": true,
					"labels": map[string]interface{}{
						"app.kubernetes.io/name": nil,
						"k8s-app":                nil,
						"kubeedge":               nil,
					},
				},
			},
			wantErr: "edgeKubeletMetrics.labels must not be empty",
		},
		{
			name: "empty labels on filtered ServiceMonitor render",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable": true,
					"labels": map[string]interface{}{
						"app.kubernetes.io/name": nil,
						"k8s-app":                nil,
						"kubeedge":               nil,
					},
				},
			},
			filter: func(name string) bool {
				return name == "templates/servicemonitor_edge_kubelet_metrics.yaml"
			},
			wantErr: "edgeKubeletMetrics.labels must not be empty",
		},
		{
			name: "endpoint missing ip",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable": true,
					"endpoints": []interface{}{
						map[string]interface{}{"nodeName": "edge-node-1"},
					},
				},
			},
			wantErr: "edgeKubeletMetrics.endpoints[].ip is required",
		},
		{
			name: "endpoint empty ip",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable": true,
					"endpoints": []interface{}{
						map[string]interface{}{"ip": "", "nodeName": "edge-node-1"},
					},
				},
			},
			wantErr: "edgeKubeletMetrics.endpoints[].ip is required",
		},
		{
			name: "empty serviceName",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable":      true,
					"serviceName": "",
				},
			},
			wantErr: "edgeKubeletMetrics.serviceName is required",
		},
		{
			name: "empty portName",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable":   true,
					"portName": "",
				},
			},
			wantErr: "edgeKubeletMetrics.portName is required",
		},
		{
			name: "empty path",
			vals: map[string]interface{}{
				"edgeKubeletMetrics": map[string]interface{}{
					"enable": true,
					"path":   "",
				},
			},
			wantErr: "edgeKubeletMetrics.path is required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderCloudCoreChart(t, tc.vals, tc.filter)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
