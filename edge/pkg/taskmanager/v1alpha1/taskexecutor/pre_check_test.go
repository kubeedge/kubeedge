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
	"errors"
	"strings"
	"testing"

	"github.com/shirou/gopsutil/disk"

	api "github.com/kubeedge/api/apis/fsm/v1alpha1"
	"github.com/kubeedge/kubeedge/common/types"
)

func stubDiskUsage(t *testing.T, usedPercent float64, err error) *[]string {
	t.Helper()
	var paths []string
	orig := diskUsage
	diskUsage = func(path string) (*disk.UsageStat, error) {
		paths = append(paths, path)
		if err != nil {
			return nil, err
		}
		return &disk.UsageStat{Path: path, UsedPercent: usedPercent}, nil
	}
	t.Cleanup(func() { diskUsage = orig })
	return &paths
}

func TestCheckDiskChecksOnlyTheRootFilesystem(t *testing.T) {
	paths := stubDiskUsage(t, 40, nil)

	if err := checkDisk(); err != nil {
		t.Fatalf("expected no error for 40%% usage, got %v", err)
	}
	if len(*paths) != 1 || (*paths)[0] != "/" {
		t.Errorf("expected only / to be checked, got %v", *paths)
	}
}

func TestCheckDiskFailsAboveTheLimit(t *testing.T) {
	stubDiskUsage(t, 95, nil)

	err := checkDisk()
	if err == nil {
		t.Fatal("expected an error for 95% usage")
	}
	if !strings.Contains(err.Error(), "exceeds the maximum allowed usage") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestCheckDiskReportsUsageErrors(t *testing.T) {
	stubDiskUsage(t, 0, errors.New("statfs failed"))

	if err := checkDisk(); err == nil || !strings.Contains(err.Error(), "statfs failed") {
		t.Errorf("expected the usage error to be returned, got %v", err)
	}
}

func TestPreCheckDiskItem(t *testing.T) {
	stubDiskUsage(t, 40, nil)
	req := types.NodeTaskRequest{Item: types.NodePreCheckRequest{CheckItem: []string{"disk"}}}

	if event := preCheck(req); event.Action != api.ActionSuccess {
		t.Errorf("expected the disk pre-check to pass, got %s: %s", event.Action, event.Msg)
	}
}
