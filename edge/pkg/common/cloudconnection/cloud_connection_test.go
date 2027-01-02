/*
Copyright 2027 The KubeEdge Authors.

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

package cloudconnection

import "testing"

func TestConnectionCountsNewConnections(t *testing.T) {
	SetConnected(false)
	t.Cleanup(func() { SetConnected(false) })
	_, n := Connection()

	SetConnected(true)
	SetConnected(true)
	if c, m := Connection(); !c || m != n+1 {
		t.Fatalf("got connected=%v connections=%d, want true %d", c, m, n+1)
	}
	SetConnected(false)
	if c, m := Connection(); c || m != n+1 {
		t.Fatalf("got connected=%v connections=%d, want false %d", c, m, n+1)
	}
	SetConnected(true)
	if _, m := Connection(); m != n+2 {
		t.Fatalf("got connections=%d, want %d", m, n+2)
	}
}
