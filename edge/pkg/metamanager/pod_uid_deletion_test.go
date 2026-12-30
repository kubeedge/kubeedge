//go:build cgo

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

package metamanager

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

func TestHandleMessagePodDeleteRequiresMatchingUID(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "meta.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})
	require.NoError(t, db.AutoMigrate(&models.Meta{}))
	service := dbclient.NewMetaServiceWithDB(db)

	const (
		oldPod      = `{"metadata":{"uid":"pod-a"}}`
		replacement = `{"metadata":{"uid":"pod-b","annotations":{"previous-uid":"pod-a"}}}`
		patch       = `{"metadata":{"labels":{"test":"present"}}}`
	)
	tests := []struct {
		name    string
		cached  string
		deleted string
		removed bool
	}{
		{name: "matching-uid", cached: oldPod, deleted: oldPod, removed: true},
		{name: "old-uid-in-replacement-annotation", cached: replacement, deleted: oldPod},
		{name: "empty-delete-uid", cached: oldPod, deleted: `{"metadata":{}}`},
		{name: "missing-cached-uid", cached: `{"metadata":{"annotations":{"previous-uid":"pod-a"}}}`, deleted: oldPod},
		{name: "non-string-cached-uid", cached: `{"metadata":{"uid":["pod-a"]}}`, deleted: `{"metadata":{"uid":"[\"pod-a\"]"}}`},
		{name: "duplicate-uid", cached: `{"metadata":{"uid":"pod-a","uid":"pod-b"}}`, deleted: oldPod},
		{name: "case-insensitive-duplicate-uid", cached: `{"metadata":{"uid":"pod-a","UID":"pod-b"}}`, deleted: oldPod},
		{name: "duplicate-metadata", cached: `{"metadata":{"uid":"pod-a"},"metadata":{"uid":"pod-b"}}`, deleted: oldPod},
		{name: "case-insensitive-duplicate-metadata", cached: `{"metadata":{"uid":"pod-a"},"Metadata":{"uid":"pod-b"}}`, deleted: oldPod},
		{name: "duplicate-uid-in-delete", cached: oldPod, deleted: `{"metadata":{"uid":"pod-b","UID":"pod-a"}}`},
		{name: "duplicate-metadata-in-delete", cached: oldPod, deleted: `{"metadata":{"uid":"pod-b"},"Metadata":{"uid":"pod-a"}}`},
		{name: "case-sensitive-uid-value", cached: oldPod, deleted: `{"metadata":{"uid":"POD-A"}}`},
		{name: "case-insensitive-single-uid", cached: `{"Metadata":{"UID":"pod-a"}}`, deleted: oldPod, removed: true},
		{name: "go-json-string-decoding", cached: `{"metadata":{"uid":"\ud800"}}`, deleted: `{"metadata":{"uid":"\ufffd"}}`, removed: true},
		{name: "invalid-cached-json", cached: `{"metadata":{"uid":"pod-a"`, deleted: oldPod},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			podKey := "pod-uid-regression/pod/" + test.name
			patchKey := "pod-uid-regression/podpatch/" + test.name
			manager := &metaManager{metaService: service}

			storePod := model.NewRawMessage().SetResourceOperation(podKey, model.InsertOperation).FillBody(test.cached)
			storePatch := model.NewRawMessage().SetResourceOperation(patchKey, model.PatchOperation).FillBody(patch)
			require.NoError(t, manager.handleMessage(storePod))
			require.NoError(t, manager.handleMessage(storePatch))

			deletePod := model.NewRawMessage().SetResourceOperation(podKey, model.DeleteOperation).FillBody(test.deleted)
			require.NoError(t, manager.handleMessage(deletePod))

			pods, err := service.QueryMeta("key", podKey)
			require.NoError(t, err)
			patches, err := service.QueryMeta("key", patchKey)
			require.NoError(t, err)
			if test.removed {
				require.Empty(t, *pods, "cached Pod")
				require.Empty(t, *patches, "cached Pod patch")
			} else {
				require.Equal(t, []string{test.cached}, *pods, "cached Pod")
				require.Equal(t, []string{patch}, *patches, "cached Pod patch")
			}
		})
	}
}
