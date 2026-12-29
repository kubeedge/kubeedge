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

package dbclient

import (
	"errors"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	operationv1alpha2 "github.com/kubeedge/api/apis/operations/v1alpha2"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

func TestUpgradeWaiting(t *testing.T) {
	const jobname, nodename = "test-job", "test-node"
	confirm := &operationv1alpha2.NodeUpgradeJobSpec{Version: "v1.20.0", RequireConfirmation: true}
	noConfirm := &operationv1alpha2.NodeUpgradeJobSpec{Version: "v1.20.0"}
	upgradeDao := NewUpgrade()
	t.Cleanup(func() { require.NoError(t, upgradeDao.Delete()) })

	requireStart := func(t *testing.T, want *operationv1alpha2.NodeUpgradeJobSpec) {
		t.Helper()
		job, node, spec, err := upgradeDao.Start()
		require.NoError(t, err)
		require.Equal(t, want, spec)
		if want != nil {
			assert.Equal(t, jobname, job)
			assert.Equal(t, nodename, node)
		}
	}
	requireRecord := func(t *testing.T, want *operationv1alpha2.NodeUpgradeJobSpec) {
		t.Helper()
		_, _, spec, err := upgradeDao.Get()
		require.NoError(t, err)
		require.Equal(t, want, spec)
	}

	t.Run("waiting upgrade starts once and then stays", func(t *testing.T) {
		require.NoError(t, upgradeDao.Save(jobname, nodename, confirm))
		requireStart(t, confirm)
		requireStart(t, nil)
		require.NoError(t, upgradeDao.DeleteWaiting())
		requireRecord(t, confirm)
	})

	t.Run("upgrade still waits when it can't be started", func(t *testing.T) {
		require.NoError(t, upgradeDao.Save(jobname, nodename, confirm))
		testErr := errors.New("test error")
		patches := gomonkey.ApplyMethodReturn(NewMetaV2Service(), "InsertOrReplaceMetaV2", testErr)
		_, _, _, err := upgradeDao.Start()
		patches.Reset()
		require.ErrorIs(t, err, testErr)
		requireStart(t, confirm)
	})

	t.Run("waiting upgrade is deleted", func(t *testing.T) {
		require.NoError(t, upgradeDao.Save(jobname, nodename, confirm))
		require.NoError(t, upgradeDao.DeleteWaiting())
		requireRecord(t, nil)
		requireStart(t, nil)
	})

	t.Run("upgrade without confirmation never waits", func(t *testing.T) {
		require.NoError(t, upgradeDao.Save(jobname, nodename, noConfirm))
		requireStart(t, nil)
		require.NoError(t, upgradeDao.DeleteWaiting())
		requireRecord(t, noConfirm)
	})

	t.Run("unreadable record is deleted", func(t *testing.T) {
		require.NoError(t, upgradeDao.Delete())
		require.NoError(t, NewMetaV2Service().InsertOrReplaceMetaV2(&models.MetaV2{
			Key:                  upgradeDao.key(jobname, nodename),
			GroupVersionResource: MetaGVRUpgrade.String(),
			Value:                "{",
		}))
		_, _, _, err := upgradeDao.Start()
		require.Error(t, err)
		require.NoError(t, upgradeDao.DeleteWaiting())
		requireRecord(t, nil)
	})
}
