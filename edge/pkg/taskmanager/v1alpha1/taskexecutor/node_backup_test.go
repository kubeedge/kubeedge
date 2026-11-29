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

package taskexecutor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupBackupRemovesPartialBackup(t *testing.T) {
	backupPath := filepath.Join(t.TempDir(), "v1.20.0")
	if err := os.MkdirAll(backupPath, 0750); err != nil {
		t.Fatal(err)
	}
	// A backup that failed while copying the binary has already copied the database
	// and the config.
	for _, name := range []string{"edgecore.db", "edgecore.yaml"} {
		if err := os.WriteFile(filepath.Join(backupPath, name), []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	cleanupBackup(backupPath)

	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Errorf("expected the partial backup %s to be removed, stat error: %v", backupPath, err)
	}
}

func TestCleanupBackupWithoutBackupDirectory(t *testing.T) {
	backupPath := filepath.Join(t.TempDir(), "missing")

	cleanupBackup(backupPath)

	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Errorf("expected %s to stay absent, stat error: %v", backupPath, err)
	}
}
