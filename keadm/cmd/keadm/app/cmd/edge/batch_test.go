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

	"github.com/stretchr/testify/assert"
)

func TestMaskSecrets(t *testing.T) {
	cases := []struct{ name, cmd, want string }{
		{"equals", "join --certport=1 --token=abc.def", "join --certport=1 --token=******"},
		{"space", "join --token abc.def --certport=1", "join --token******"},
		{"shorthand", "join -t abc.def --certport=1", "join -t******"},
		{"shorthand attached", "join -tabc.def", "join -t******"},
		{"line continuation", "join --token=\\\n abc.def", "join --token=******"},
		{"dashes in quotes", `join --set modules.eventBus.mqttPassword="abc --def" --certport=1`,
			"join --set modules.eventBus.mqttPassword=******"},
		{"set token", "join --set modules.edgeHub.token=abc.def", "join --set modules.edgeHub.token=******"},
		{"argument ending in token", "join -i edge-token --token abc.def", "join -i edge-token******"},
		{"single dash", "join -token abc.def", "join -t******"},
		{"no secret", "join --tarballpath=/tmp/x --edgenode-name=n-t1", "join --tarballpath=/tmp/x --edgenode-name=n-t1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, maskSecrets(c.cmd))
		})
	}
}

func TestBatchConfigErrorHidesValues(t *testing.T) {
	cases := []struct{ name, auth, want string }{
		{"scalar", "passwordAuth: s3cr3t", "line 5: cannot unmarshal <redacted> into common.PasswordAuth"},
		{"scalar with backtick", "passwordAuth: 's3`cr3t'", "line 5: cannot unmarshal <redacted> into common.PasswordAuth"},
		{"tag", "passwordAuth: !s3cr3t", "line 5: cannot unmarshal <redacted> into common.PasswordAuth"},
		{"bare tag", "passwordAuth: ! my s3cr3t", "line 5: cannot unmarshal <redacted> into common.PasswordAuth"},
		{"double tag", "passwordAuth: !!s3cr3t", "line 5: cannot unmarshal <redacted> into common.PasswordAuth"},
		{"two errors", "passwordAuth: s3cr3t\n        privateKeyAuth: s3cr3t", "; line 6: cannot unmarshal <redacted> into"},
		{"unknown anchor", "passwordAuth: {password: *s3cr3t}", "unknown <redacted> referenced"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			config := "nodes:\n  - nodeName: n\n    ssh:\n      auth:\n        " + c.auth + "\n"
			assert.NoError(t, os.WriteFile(file, []byte(config), 0600))
			cmd := NewEdgeBatchProcess()
			assert.NoError(t, cmd.Flags().Set("config", file))

			err := cmd.PreRunE(cmd, nil)
			assert.ErrorContains(t, err, c.want)
			assert.NotContains(t, err.Error(), "s3")
			assert.NotContains(t, err.Error(), "cr3t")
		})
	}
}

func TestBatchTemplateErrorHidesToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	config := "nodes:\n  - nodeName: n\n    keadmCmd: join --token={{s3cr3t}}\n"
	assert.NoError(t, os.WriteFile(file, []byte(config), 0600))
	cmd := NewEdgeBatchProcess()
	assert.NoError(t, cmd.Flags().Set("config", file))
	assert.EqualError(t, cmd.PreRunE(cmd, nil), "keadmCmd of node n is not a valid template, a placeholder looks like {{.token}}")
}
