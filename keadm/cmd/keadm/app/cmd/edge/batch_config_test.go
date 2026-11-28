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

package edge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestBatchConfigValidation(t *testing.T) {
	const missingMapping = "batch config must contain a YAML mapping"
	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "empty", wantErr: missingMapping},
		{name: "null", content: "null\n", wantErr: missingMapping},
		{name: "comment only", content: "# batch config\n", wantErr: missingMapping},
		{name: "malformed YAML", content: "nodes: [\n", wantErr: "error unmarshaling config data"},
		{name: "valid mapping", content: "nodes:\n- nodeName: edge-1\n  keadmCmd: keadm version\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0600))

			cmd := NewEdgeBatchProcess()
			cmd.SetArgs([]string{"-c", path})
			ran := false
			cmd.RunE = func(*cobra.Command, []string) error {
				ran = true
				return nil
			}
			err := cmd.Execute()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				require.False(t, ran, "invalid config reached the batch executor")
				return
			}
			require.NoError(t, err)
			require.True(t, ran, "valid config should reach the batch executor")
		})
	}
}
