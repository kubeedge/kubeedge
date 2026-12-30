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

	"github.com/stretchr/testify/require"
)

func TestJoinChecksSetsFirst(t *testing.T) {
	require.NoError(t, checkSets([]string{
		`modules.edged.tailoredKubeletConfig.clusterDNS={10.4.0.1}`,
		"modules.edged.enable=false",
	}))

	// The pre-run script is the first thing that a join runs.
	marker := filepath.Join(t.TempDir(), "started")
	script := filepath.Join(t.TempDir(), "pre-run.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0700))

	cmd := NewEdgeJoin()
	require.NoError(t, cmd.ParseFlags([]string{
		"--pre-run=" + script,
		"--set=modules.edged.enable=false",
		"--set=modules.eventBus.mqttPassword=abc,def",
	}))
	require.EqualError(t, cmd.PreRunE(cmd, nil), "invalid --set value: "+
		"item 2 has no equals sign, a value with a comma must be in double quotes")
	require.NoFileExists(t, marker)
}
