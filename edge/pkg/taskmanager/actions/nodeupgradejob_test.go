/*
Copyright 2025 The KubeEdge Authors.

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

package actions

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
	"k8s.io/klog/v2"

	cfgv1alpha2 "github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	operationsv1alpha2 "github.com/kubeedge/api/apis/operations/v1alpha2"
	"github.com/kubeedge/kubeedge/edge/cmd/edgecore/app/options"
	"github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/pkg/containers"
	taskmsg "github.com/kubeedge/kubeedge/pkg/nodetask/message"
	upgradeedge "github.com/kubeedge/kubeedge/pkg/upgrade/edge"
	"github.com/kubeedge/kubeedge/pkg/util/execs"
)

func TestNodeUpgradeJobPreRun(t *testing.T) {
	ctx := context.TODO()
	specser := &cachedSpecSerializer{
		spec: &operationsv1alpha2.NodeUpgradeJobSpec{},
	}
	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}

	var saveUpgradeSpecCalled bool
	patches := gomonkey.NewPatches()
	defer patches.Reset()

	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.Upgrade)(nil)), "SaveStarted",
		func(jobname, nodename string, spec *operationsv1alpha2.NodeUpgradeJobSpec) error {
			saveUpgradeSpecCalled = true
			return nil
		})

	err := h.preRun(ctx, "", "", "", specser)
	require.NoError(t, err)
	assert.True(t, saveUpgradeSpecCalled)
}

func TestNodeUpgradeJobPostRun(t *testing.T) {
	ctx := context.TODO()
	specser := &cachedSpecSerializer{
		spec: &operationsv1alpha2.NodeUpgradeJobSpec{},
	}
	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}

	var deleteUpgradeSpecCalled bool
	patches := gomonkey.NewPatches()
	defer patches.Reset()

	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.Upgrade)(nil)), "Delete",
		func() error {
			deleteUpgradeSpecCalled = true
			return nil
		})

	err := h.postRun(ctx, "", "", "", specser)
	require.NoError(t, err)
	assert.True(t, deleteUpgradeSpecCalled)
}

func TestNodeUpgradeJobCheckItems(t *testing.T) {
	ctx := context.TODO()
	specser := &cachedSpecSerializer{
		spec: &operationsv1alpha2.NodeUpgradeJobSpec{
			CheckItems: []string{"cpu", "mem", "disk"},
			Image:      "kubeedge/installation-package",
			Version:    "v1.21.0",
		},
	}
	cfg := &cfgv1alpha2.EdgeCoreConfig{
		Modules: &cfgv1alpha2.Modules{
			Edged: &cfgv1alpha2.Edged{
				TailoredKubeletConfig: &cfgv1alpha2.TailoredKubeletConfiguration{
					ContainerRuntimeEndpoint: "unix:///var/run/containerd/containerd.sock",
					CgroupDriver:             "systemd",
				},
			},
		},
	}
	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}

	t.Run("check items failed", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyFunc(PreCheck, func([]string) error {
			return errors.New("test error")
		})

		resp := h.checkItems(ctx, "", "", specser)
		assert.EqualError(t, resp.Error(), "test error")
	})

	t.Run("check items success", func(t *testing.T) {
		var pullImageCalled, copyResourcesCalled bool
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyFunc(PreCheck, func([]string) error {
			return nil
		})
		patches.ApplyFunc(options.GetEdgeCoreConfig, func() *cfgv1alpha2.EdgeCoreConfig {
			return cfg
		})
		patches.ApplyFunc(containers.NewContainerRuntime, func(endpoint, cgroupDriver string,
		) (containers.ContainerRuntime, error) {
			assert.Equal(t, cfg.Modules.Edged.TailoredKubeletConfig.ContainerRuntimeEndpoint, endpoint)
			assert.Equal(t, cfg.Modules.Edged.TailoredKubeletConfig.CgroupDriver, cgroupDriver)
			return &containers.ContainerRuntimeImpl{}, nil
		})
		patches.ApplyMethodFunc(reflect.TypeOf(&containers.ContainerRuntimeImpl{}), "PullImage",
			func(_ctx context.Context, image string, _authConfig *runtimeapi.AuthConfig, _sandboxConfig *runtimeapi.PodSandboxConfig) error {
				pullImageCalled = true
				assert.Equal(t, "kubeedge/installation-package:v1.21.0", image)
				return nil
			})
		patches.ApplyMethodFunc(reflect.TypeOf(&containers.ContainerRuntimeImpl{}), "CopyResources",
			func(_ctx context.Context, edgeImage string, files map[string]string) error {
				copyResourcesCalled = true
				assert.Equal(t, "kubeedge/installation-package:v1.21.0", edgeImage)
				hostpath, ok := files["/usr/local/bin/keadm"]
				assert.True(t, ok)
				assert.Equal(t, "/usr/local/bin/keadm", hostpath)
				return nil
			})

		resp := h.checkItems(ctx, "", "", specser)
		require.NoError(t, resp.Error())
		assert.True(t, pullImageCalled)
		assert.True(t, copyResourcesCalled)
	})
}

func TestNodeUpgradeJobWaitingConfirmation(t *testing.T) {
	ctx := context.TODO()
	specser := &cachedSpecSerializer{
		spec: &operationsv1alpha2.NodeUpgradeJobSpec{
			RequireConfirmation: true,
		},
	}

	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}
	var saveErr error
	patches := gomonkey.NewPatches()
	defer patches.Reset()
	patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.Upgrade)(nil)), "Save",
		func(string, string, *operationsv1alpha2.NodeUpgradeJobSpec) error { return saveErr })

	resp := h.waitingConfirmation(ctx, "", "", specser)
	assert.NoError(t, resp.Error())
	assert.True(t, resp.NeedInterrupt())

	saveErr = errors.New("test error")
	resp = h.waitingConfirmation(ctx, "", "", specser)
	assert.EqualError(t, resp.Error(), "test error")
}

func TestNodeUpgradeJobBackup(t *testing.T) {
	ctx := context.TODO()
	specser := &cachedSpecSerializer{
		spec: &operationsv1alpha2.NodeUpgradeJobSpec{},
	}
	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}

	t.Run("exec backup command failed", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyMethod(reflect.TypeOf((*execs.Command)(nil)), "Exec",
			func(_cmd *execs.Command) error {
				return errors.New("test run command error")
			})

		resp := h.backup(ctx, "", "", specser)
		require.ErrorContains(t, resp.Error(), "test run command error")
	})

	t.Run("exec backup command failed", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyMethod(reflect.TypeOf((*execs.Command)(nil)), "Exec",
			func(_cmd *execs.Command) error {
				return errors.New("test run command error")
			})

		resp := h.backup(ctx, "", "", specser)
		require.ErrorContains(t, resp.Error(), "test run command error")
	})

	t.Run("backup command reports a successful result", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyMethod(reflect.TypeOf((*execs.Command)(nil)), "Exec",
			func(cmd *execs.Command) error {
				assert.Equal(t, "bash -c keadm backup edge", cmd.GetCommand())
				return nil
			})
		patches.ApplyFunc(upgradeedge.ParseJSONReporterInfo, func() (upgradeedge.JSONReporterInfo, error) {
			return upgradeedge.JSONReporterInfo{
				Success: true,
			}, nil
		})
		patches.ApplyFunc(upgradeedge.RemoveJSONReporterInfo, func() error {
			return nil
		})

		resp := h.backup(ctx, "", "", specser)
		require.NoError(t, resp.Error())
	})

	t.Run("backup command reports a failed result", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyMethod(reflect.TypeOf((*execs.Command)(nil)), "Exec",
			func(cmd *execs.Command) error {
				assert.Equal(t, "bash -c keadm backup edge", cmd.GetCommand())
				return nil
			})
		patches.ApplyFunc(upgradeedge.ParseJSONReporterInfo, func() (upgradeedge.JSONReporterInfo, error) {
			return upgradeedge.JSONReporterInfo{
				Success: false,
			}, nil
		})
		patches.ApplyFunc(upgradeedge.RemoveJSONReporterInfo, func() error {
			return nil
		})

		resp := h.backup(ctx, "", "", specser)
		require.ErrorContains(t, resp.Error(), "keadm backup failed")
	})
}

func TestNodeUpgradeJobUpgradeNotStarted(t *testing.T) {
	const valid = `{"version":"v1.21.0"}`
	for _, c := range []struct{ name, spec, want string }{
		{"version", `{"version":"1.21.0"}`, "invalid version 1.21.0"},
		{"image", `{"version":"v1.21.0","image":"a b"}`, "invalid image repo a b"},
		{"log file", valid, "failed to open keadm log file: test error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var reported []string
			patches := gomonkey.NewPatches()
			defer patches.Reset()
			patches.ApplyFunc(options.GetEdgeCoreConfig, func() *cfgv1alpha2.EdgeCoreConfig {
				return &cfgv1alpha2.EdgeCoreConfig{DataBase: &cfgv1alpha2.DataBase{}}
			})
			patches.ApplyFunc(os.OpenFile, func(string, int, os.FileMode) (*os.File, error) {
				return nil, errors.New("test error")
			})
			patches.ApplyMethod(reflect.TypeOf((*execs.Command)(nil)), "Exec",
				func(cmd *execs.Command) error {
					t.Errorf("unexpected command %s", cmd.GetCommand())
					return nil
				})
			patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.Upgrade)(nil)), "SaveStarted",
				func(string, string, *operationsv1alpha2.NodeUpgradeJobSpec) error { return nil })
			patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.Upgrade)(nil)), "Delete", func() error { return nil })
			patches.ApplyFunc(message.ReportNodeTaskStatus, func(_ taskmsg.Resource, msg taskmsg.UpstreamMessage) {
				assert.False(t, msg.Succ)
				reported = append(reported, msg.Action+": "+msg.Reason)
			})

			newNodeUpgradeJobRunner().RunAction(context.Background(), "job", "node",
				string(operationsv1alpha2.NodeUpgradeJobActionUpgrade), []byte(c.spec))
			assert.Equal(t, []string{"Upgrade: " + c.want, "RollBack: nothing to roll back, the upgrade has not started: " + c.want}, reported)
		})
	}
}

func TestNodeUpgradeJobUpgrade(t *testing.T) {
	t.Run("standard upgrade command args", func(t *testing.T) {
		spec := &operationsv1alpha2.NodeUpgradeJobSpec{
			Version: "v1.21.0",
		}

		args := buildNodeUpgradeJobCommandArgs(spec)

		assert.Equal(t, []string{
			"upgrade", "edge",
			"--force",
			"--toVersion", "v1.21.0",
		}, args)
	})

	t.Run("custom image repository upgrade command args", func(t *testing.T) {
		spec := &operationsv1alpha2.NodeUpgradeJobSpec{
			Version: "v1.21.0",
			Image:   "custom.com/kubeedge/installation-package",
		}

		args := buildNodeUpgradeJobCommandArgs(spec)

		assert.Equal(t, []string{
			"upgrade", "edge",
			"--force",
			"--toVersion", "v1.21.0",
			"--image", "custom.com/kubeedge/installation-package",
		}, args)
	})

	t.Run("malicious fields are kept as argv values", func(t *testing.T) {
		spec := &operationsv1alpha2.NodeUpgradeJobSpec{
			Version: "v1.21.0; touch /tmp/pwned",
			Image:   "custom.com/kubeedge/installation-package$(touch /tmp/pwned)",
		}

		args := buildNodeUpgradeJobCommandArgs(spec)

		assert.Equal(t, []string{
			"upgrade", "edge",
			"--force",
			"--toVersion", "v1.21.0; touch /tmp/pwned",
			"--image", "custom.com/kubeedge/installation-package$(touch /tmp/pwned)",
		}, args)
	})
}

func TestNodeUpgradeJobRollback(t *testing.T) {
	ctx := context.TODO()
	specser := &cachedSpecSerializer{}
	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}

	patches := gomonkey.NewPatches()
	defer patches.Reset()

	patches.ApplyMethod(reflect.TypeOf((*execs.Command)(nil)), "Exec",
		func(cmd *execs.Command) error {
			assert.Equal(t, "bash -c keadm rollback edge >> /tmp/keadm.log 2>&1", cmd.GetCommand())
			return nil
		})

	resp := h.rollback(ctx, "", "", specser)
	require.NoError(t, resp.Error())
}

func TestNodeUpgradeJobReportActionStatus(t *testing.T) {
	var (
		jobName  = "test-job"
		nodeName = "node1"
	)
	cases := []struct {
		name        string
		resp        ActionResponse
		action      string
		extendEmpty bool
	}{
		{
			name:        "check successful",
			resp:        &nodeUpgradeJobActionResponse{},
			action:      string(operationsv1alpha2.NodeUpgradeJobActionCheck),
			extendEmpty: true,
		},
		{
			name: "upgrade failed",
			resp: &nodeUpgradeJobActionResponse{
				FromVersion: "v1.20.0",
				ToVersion:   "v1.21.0",
				baseActionResponse: baseActionResponse{
					err: errors.New("test error"),
				},
			},
			action: string(operationsv1alpha2.NodeUpgradeJobActionUpgrade),
		},
		{
			name: "rollback successful",
			resp: &nodeUpgradeJobActionResponse{
				FromVersion: "v1.21.0",
				ToVersion:   "v1.20.0",
			},
			action: string(operationsv1alpha2.NodeUpgradeJobActionBackUp),
		},
		{
			name:        "backup pre-run failed",
			resp:        &baseActionResponse{err: errors.New("test error")},
			action:      string(operationsv1alpha2.NodeUpgradeJobActionBackUp),
			extendEmpty: true,
		},
		{
			name:        "upgrade pre-run failed",
			resp:        &baseActionResponse{err: errors.New("test error")},
			action:      string(operationsv1alpha2.NodeUpgradeJobActionUpgrade),
			extendEmpty: true,
		},
		{
			name:        "rollback pre-run failed",
			resp:        &baseActionResponse{err: errors.New("test error")},
			action:      string(operationsv1alpha2.NodeUpgradeJobActionRollBack),
			extendEmpty: true,
		},
	}

	h := nodeUpgradeJobActionHandler{
		logger: klog.Background(),
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var reported bool
			patches := gomonkey.NewPatches()
			defer patches.Reset()

			patches.ApplyFunc(message.ReportNodeTaskStatus, func(_res taskmsg.Resource, msgbody taskmsg.UpstreamMessage) {
				reported = true
				assert.Equal(t, c.action, msgbody.Action)
				if c.extendEmpty {
					assert.Empty(t, msgbody.Extend)
				} else {
					assert.NotEmpty(t, msgbody.Extend)
				}
				if c.resp.Error() == nil {
					assert.True(t, msgbody.Succ)
				} else {
					assert.False(t, msgbody.Succ)
					assert.Equal(t, c.resp.Error().Error(), msgbody.Reason)
				}
			})

			require.NotPanics(t, func() {
				h.reportActionStatus(jobName, nodeName, c.action, c.resp)
			})
			assert.True(t, reported)
		})
	}
}

// confirm-upgrade starts the upgrade of a waiting record, so there must be none until the check of
// the new job has passed. The record of a started upgrade stays for the report of its result.
func TestNodeUpgradeJobRecordNeedsCheck(t *testing.T) {
	type upgradeRecord struct {
		job     string
		started bool
	}
	var (
		none       = upgradeRecord{}
		oldWaiting = upgradeRecord{job: "old"}
		oldStarted = upgradeRecord{job: "old", started: true}
		newWaiting = upgradeRecord{job: "new"}
		checkErr   = errors.New("test error")
	)
	for _, c := range []struct {
		name        string
		old         upgradeRecord
		checkErr    error
		duringCheck upgradeRecord
		after       upgradeRecord
	}{
		{"old job waits, check passes", oldWaiting, nil, none, newWaiting},
		{"old job waits, check fails", oldWaiting, checkErr, none, none},
		{"old job started, check passes", oldStarted, nil, oldStarted, newWaiting},
		{"old job started, check fails", oldStarted, checkErr, oldStarted, oldStarted},
	} {
		t.Run(c.name, func(t *testing.T) {
			var duringCheck upgradeRecord
			var v1alpha1Deleted bool
			record := c.old
			patches := gomonkey.NewPatches()
			defer patches.Reset()
			patches.ApplyFunc(options.GetEdgeCoreConfig, func() *cfgv1alpha2.EdgeCoreConfig {
				return &cfgv1alpha2.EdgeCoreConfig{DataBase: &cfgv1alpha2.DataBase{}}
			})
			dao := reflect.TypeOf((*dbclient.Upgrade)(nil))
			patches.ApplyMethodFunc(dao, "Save",
				func(jobname, _ string, _ *operationsv1alpha2.NodeUpgradeJobSpec) error {
					record = upgradeRecord{job: jobname}
					return nil
				})
			patches.ApplyMethodFunc(dao, "DeleteWaiting", func() error {
				if !record.started {
					record = none
				}
				return nil
			})
			patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.UpgradeV1alpha1)(nil)), "Delete", func() error {
				v1alpha1Deleted = true
				return nil
			})
			patches.ApplyFunc(message.ReportNodeTaskStatus, func(taskmsg.Resource, taskmsg.UpstreamMessage) {})

			r := newNodeUpgradeJobRunner()
			check := string(operationsv1alpha2.NodeUpgradeJobActionCheck)
			r.addAction(check, func(context.Context, string, string, SpecSerializer) ActionResponse {
				duringCheck = record
				return &nodeUpgradeJobActionResponse{baseActionResponse: baseActionResponse{err: c.checkErr}}
			})
			r.RunAction(context.Background(), "new", "node", check, []byte(`{"requireConfirmation":true}`))

			assert.True(t, v1alpha1Deleted)
			assert.Equal(t, c.duringCheck, duringCheck)
			assert.Equal(t, c.after, record)
		})
	}
}
