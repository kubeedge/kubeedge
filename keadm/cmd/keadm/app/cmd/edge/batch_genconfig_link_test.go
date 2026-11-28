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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runGenConfigCmdInDir executes the real `keadm batch gen-config` command with
// dir as the working directory, the way the CLI resolves the output path.
func runGenConfigCmdInDir(t *testing.T, dir string) error {
	t.Helper()
	t.Chdir(dir)

	cmd := NewEdgeBatchProcess()
	cmd.SetArgs([]string{"gen-config"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	return cmd.Execute()
}

// repoRootDir walks up from start until the directory containing go.mod,
// so the test does not depend on the depth of its own path.
func repoRootDir(t *testing.T, start string) string {
	t.Helper()
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, parent, dir, "go.mod not found above %s", start)
		dir = parent
	}
}

func TestBatchGenConfigDesignDocLink(t *testing.T) {
	// Capture the package directory before any subtest changes the working
	// directory; the repository lookup below needs it.
	pkgDir, err := os.Getwd()
	require.NoError(t, err)

	t.Run("generates the template in an empty directory", func(t *testing.T) {
		dir := t.TempDir()

		err := runGenConfigCmdInDir(t, dir)

		require.NoError(t, err)
		got, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
		require.NoError(t, err)
		assert.Equal(t, getConfigTemplate(), string(got))
	})

	// Regression test for https://github.com/kubeedge/kubeedge/issues/7491
	t.Run("first line links to the existing design document", func(t *testing.T) {
		dir := t.TempDir()

		err := runGenConfigCmdInDir(t, dir)

		require.NoError(t, err)
		got, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
		require.NoError(t, err)
		firstLine := strings.SplitN(string(got), "\n", 2)[0]
		assert.Equal(t,
			"# detailed design: https://github.com/kubeedge/kubeedge/blob/master/docs/proposals/sig-cluster-lifecycle/batch-node-process.md",
			firstLine)
	})

	// The URL must point to a proposal file that exists in this repository,
	// so the test keeps failing if the path is broken again by a move.
	t.Run("the design document referenced by the template exists", func(t *testing.T) {
		line := strings.SplitN(getConfigTemplate(), "\n", 2)[0]
		const prefix = "# detailed design: "
		require.True(t, strings.HasPrefix(line, prefix), "template first line must be a %q comment", prefix)
		url := strings.TrimPrefix(line, prefix)

		const blob = "https://github.com/kubeedge/kubeedge/blob/master/"
		require.True(t, strings.HasPrefix(url, blob),
			"design doc URL must point inside the kubeedge/kubeedge repository at master, got %q", url)
		relPath := strings.TrimPrefix(url, blob)

		repoRoot := repoRootDir(t, pkgDir)
		_, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(relPath)))
		assert.NoError(t, err, "the design document linked by the template must exist in the repository")
	})
}
