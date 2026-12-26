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

package client

import "testing"

// The cloud sends an empty pod and an error that is no StatusError when it cannot reach the API server.
func TestHandlePodRespWithoutPod(t *testing.T) {
	for _, content := range []string{
		`{"Object":{"metadata":{"creationTimestamp":null}},"Err":{"Op":"Patch","URL":"https://example.com","Err":{}}}`,
		`{"Object":null,"Err":null}`,
	} {
		if pod, err := handlePodResp("default/podpatch/a", []byte(content)); err == nil {
			t.Errorf("%s: got pod %v without an error", content, pod)
		}
	}
}
