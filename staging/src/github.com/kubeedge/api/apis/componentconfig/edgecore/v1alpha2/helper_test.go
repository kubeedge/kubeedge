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

package v1alpha2

import (
	"path/filepath"
	"testing"
)

// TestWriteToKeepsFalseOverDefaults writes a config the way keadm join does and
// loads it the way edgecore does, on top of the defaults. Fields that default to
// true must keep a false value across that round trip.
func TestWriteToKeepsFalseOverDefaults(t *testing.T) {
	cfg := NewDefaultEdgeCoreConfig()
	cfg.Modules.EdgeHub.RotateCertificates = false
	cfg.Modules.Edged.TailoredKubeletFlag.RegisterSchedulable = false

	file := filepath.Join(t.TempDir(), "edgecore.yaml")
	if err := cfg.WriteTo(file); err != nil {
		t.Fatalf("WriteTo() error = %v", err)
	}

	got := NewDefaultEdgeCoreConfig()
	if err := got.Parse(file); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if got.Modules.EdgeHub.RotateCertificates {
		t.Errorf("EdgeHub.RotateCertificates = true, want false")
	}
	if got.Modules.Edged.TailoredKubeletFlag.RegisterSchedulable {
		t.Errorf("Edged.TailoredKubeletFlag.RegisterSchedulable = true, want false")
	}
}
