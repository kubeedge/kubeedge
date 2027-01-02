//go:build !windows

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

package certs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("want mode %o for %s, actual %o", want, path, got)
	}
}

func TestWriteDERToPEMFileMode(t *testing.T) {
	// Clear the umask so that it does not hide the modes that are asked for.
	oldUmask := syscall.Umask(0)
	defer syscall.Umask(oldUmask)

	t.Run("new directory and file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "certs")
		file := filepath.Join(dir, "server.key")
		if _, err := WriteDERToPEMFile(file, "test data", []byte("test")); err != nil {
			t.Fatal(err)
		}
		assertMode(t, dir, 0700)
		assertMode(t, file, 0600)
	})

	t.Run("existing directory and file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "certs")
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "server.key")
		if err := os.WriteFile(file, []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := WriteDERToPEMFile(file, "test data", []byte("test")); err != nil {
			t.Fatal(err)
		}
		assertMode(t, dir, 0755)
		assertMode(t, file, 0600)
	})
}
