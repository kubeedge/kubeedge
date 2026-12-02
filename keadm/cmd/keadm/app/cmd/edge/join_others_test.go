//go:build !windows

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
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/util"
	"github.com/kubeedge/kubeedge/keadm/cmd/keadm/app/cmd/util/extsystem"
)

type createFailExtSystem struct {
	extsystem.ExtSystem
}

func (createFailExtSystem) ServiceCreate(_, _ string, _ []string, _ map[string]string) error {
	return errors.New("write failed")
}

func TestCreateEdgeCoreService(t *testing.T) {
	var hasSystemd bool
	patches := gomonkey.ApplyFunc(util.HasSystemd, func() bool { return hasSystemd })
	defer patches.Reset()

	t.Run("no init system", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		hasSystemd = false
		assert.NoError(t, createEdgeCoreService())
	})

	t.Run("no init system on a systemd host", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		hasSystemd = true
		assert.ErrorContains(t, createEdgeCoreService(), "failed to get ext system")
	})

	t.Run("openrc", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "openrc"), nil, 0o755))
		t.Setenv("PATH", dir)
		hasSystemd = true
		assert.NoError(t, createEdgeCoreService())
	})

	t.Run("service create fails", func(t *testing.T) {
		p := gomonkey.ApplyFunc(extsystem.GetExtSystem, func() (extsystem.ExtSystem, error) {
			return createFailExtSystem{}, nil
		})
		defer p.Reset()
		assert.ErrorContains(t, createEdgeCoreService(), "failed to create edgecore systemd service")
	})
}
