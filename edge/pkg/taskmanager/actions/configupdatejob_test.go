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

package actions

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"

	operationsv1alpha2 "github.com/kubeedge/api/apis/operations/v1alpha2"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/pkg/util/keadmset"
)

const (
	testConfigUpdateCommand = "config-update"
	testConfigUpdateSetFlag = "--set"
)

func fakeKeadm(t *testing.T, script string) {
	dir := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "keadm"), []byte("#!/bin/sh\n"+script+"\n"), 0700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestBuildConfigUpdateArgsDoesNotUseShell(t *testing.T) {
	updateFields := map[string]string{
		"modules.edgehub.websocket.url":           "ws://127.0.0.1:10000/e632aba927ea4ac2b575ec1603d56f10/events",
		"modules.edgehub.websocket.writeDeadline": "30; touch /tmp/pwned",
	}

	args := buildConfigUpdateArgs(updateFields)

	if len(args) != 3 {
		t.Fatalf("expected 3 args, got %d: %v", len(args), args)
	}
	if args[0] != testConfigUpdateCommand {
		t.Fatalf("expected config-update subcommand, got %q", args[0])
	}
	if args[1] != testConfigUpdateSetFlag {
		t.Fatalf("expected --set flag, got %q", args[1])
	}
	if !strings.Contains(args[2], "30; touch /tmp/pwned") {
		t.Fatalf("expected update value to remain a single argv value, got %q", args[2])
	}

	joined := strings.Join(args, " ")
	if strings.Contains(joined, "bash -c") || strings.Contains(joined, "sh -c") {
		t.Fatalf("args must not invoke a shell: %v", args)
	}
}

func TestBuildConfigUpdateArgsSortsFields(t *testing.T) {
	updateFields := map[string]string{
		"z.key": "z",
		"a.key": "a",
	}

	args := buildConfigUpdateArgs(updateFields)

	if len(args) != 3 {
		t.Fatalf("expected 3 args, got %d: %v", len(args), args)
	}
	if args[0] != testConfigUpdateCommand {
		t.Fatalf("expected config-update subcommand, got %q", args[0])
	}
	if args[1] != testConfigUpdateSetFlag {
		t.Fatalf("expected --set flag, got %q", args[1])
	}
	if args[2] != "a.key=a,z.key=z" {
		t.Fatalf("unexpected --set value: %q", args[2])
	}
}

func TestBuildConfigUpdateArgsEmptyFields(t *testing.T) {
	args := buildConfigUpdateArgs(map[string]string{})

	if len(args) != 3 {
		t.Fatalf("expected 3 args, got %d: %v", len(args), args)
	}
	if args[0] != testConfigUpdateCommand || args[1] != testConfigUpdateSetFlag || args[2] != "" {
		t.Fatalf("unexpected args for empty update fields: %v", args)
	}
}

func TestConfigUpdateJobUpdateConfig(t *testing.T) {
	var (
		ctx      = context.TODO()
		jobName  = "test-job"
		nodeName = "test-node"
		spec     = &operationsv1alpha2.ConfigUpdateJobSpec{
			UpdateFields: map[string]string{"modules.edgehub.heartbeat": "20"},
		}
		specser = &cachedSpecSerializer{spec: spec}
		h       = configUpdateJobActionHandler{logger: klog.Background()}
	)

	t.Run("failed to save config update record", func(t *testing.T) {
		var runCmdCalled bool
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.ConfigUpdate)(nil)), "Save",
			func(string, string, *operationsv1alpha2.ConfigUpdateJobSpec) error {
				return errors.New("test error")
			})
		patches.ApplyMethod(reflect.TypeOf((*exec.Cmd)(nil)), "CombinedOutput",
			func(*exec.Cmd) ([]byte, error) {
				runCmdCalled = true
				return nil, nil
			})

		resp := h.updateConfig(ctx, jobName, nodeName, specser)
		require.ErrorContains(t, resp.Error(), "failed to save config update record")
		assert.False(t, runCmdCalled)
	})

	t.Run("edgecore is not restarted", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			cmdErr error
		}{
			{name: "config update successful"},
			{name: "config update failed", cmdErr: errors.New("exit status 1")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var (
					savedJob, savedNode string
					savedSpec           *operationsv1alpha2.ConfigUpdateJobSpec
					deleteCalled        bool
				)
				patches := gomonkey.NewPatches()
				defer patches.Reset()

				patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.ConfigUpdate)(nil)), "Save",
					func(jobname, nodename string, spec *operationsv1alpha2.ConfigUpdateJobSpec) error {
						savedJob, savedNode, savedSpec = jobname, nodename, spec
						return nil
					})
				patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.ConfigUpdate)(nil)), "Delete",
					func() error {
						deleteCalled = true
						return nil
					})
				patches.ApplyMethod(reflect.TypeOf((*exec.Cmd)(nil)), "CombinedOutput",
					func(*exec.Cmd) ([]byte, error) {
						// The record must be saved before keadm config-update restarts edgecore.
						assert.Equal(t, jobName, savedJob)
						return []byte("output"), tc.cmdErr
					})

				resp := h.updateConfig(ctx, jobName, nodeName, specser)
				if tc.cmdErr != nil {
					require.ErrorContains(t, resp.Error(), "update config failed")
				} else {
					require.NoError(t, resp.Error())
				}
				assert.Equal(t, jobName, savedJob)
				assert.Equal(t, nodeName, savedNode)
				assert.Equal(t, spec, savedSpec)
				// The action reports the result itself, so the record is no longer needed.
				assert.True(t, deleteCalled)
			})
		}
	})

	t.Run("failed to delete config update record", func(t *testing.T) {
		patches := gomonkey.NewPatches()
		defer patches.Reset()

		patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.ConfigUpdate)(nil)), "Save",
			func(string, string, *operationsv1alpha2.ConfigUpdateJobSpec) error {
				return nil
			})
		patches.ApplyMethodFunc(reflect.TypeOf((*dbclient.ConfigUpdate)(nil)), "Delete",
			func() error {
				return errors.New("test error")
			})
		patches.ApplyMethod(reflect.TypeOf((*exec.Cmd)(nil)), "CombinedOutput",
			func(*exec.Cmd) ([]byte, error) {
				return nil, nil
			})

		// The record is only used after a restart, failing to delete it must not fail the action.
		resp := h.updateConfig(ctx, jobName, nodeName, specser)
		require.NoError(t, resp.Error())
	})
}

func TestCheckConfigUpdateFields(t *testing.T) {
	const (
		bareComma = "the value of key has a comma outside double quotes and braces"
		bareSpace = "the value of key has a space outside double quotes and braces"
		unclosed  = "the value of key has an unclosed double quote or brace: close it, or update this field in a job of its own"
		hidden    = "the value of key has a comma and an equals sign after a double quote or brace inside it"
		badName   = "a field name has an equals sign, comma, double quote or brace"
	)
	cases := []struct {
		name   string
		fields map[string]string
		want   string
	}{
		{"no fields", nil, "no fields to update"},
		{"plain", map[string]string{"key": "abc"}, ""},
		{"list", map[string]string{"key": "{1.1.1.1,2.2.2.2}"}, ""},
		{"double quotes", map[string]string{"key": `"abc,def"`}, ""},
		{"bare comma", map[string]string{"key": "abc,s3cr3t=ghi"}, bareComma},
		{"single quotes", map[string]string{"key": "'abc,s3cr3t'"}, bareComma},
		{"comma after a list", map[string]string{"key": "{a,b},s3cr3t"}, bareComma},
		{"unclosed quote", map[string]string{"key": `s3cr3t"b`, "heartbeat": "7"}, unclosed},
		{"unclosed brace", map[string]string{"key": "s3cr3t{b", "heartbeat": "7"}, unclosed},
		{"unclosed quote, only field", map[string]string{"key": `a"b`}, ""},
		{"unclosed quote and equals sign", map[string]string{"key": `a"b=`}, ""},
		{"field syntax after a quote", map[string]string{"key": `s3cr3t"b,c=d"e`}, hidden},
		{"quoted field syntax", map[string]string{"key": `"abc,def=ghi"`}, ""},
		{"quoted brace", map[string]string{"key": `"a{b"`, "heartbeat": "7"}, ""},
		{"space", map[string]string{"key": "s3cr3t b"}, bareSpace},
		{"space in single quotes", map[string]string{"key": "'s3cr3t b'"}, bareSpace},
		{"space in double quotes", map[string]string{"key": `"a b"`}, ""},
		{"space in a list", map[string]string{"key": "{a, b}"}, ""},
		{"spaces around", map[string]string{"key": " 7\n"}, ""},
		{"equals sign", map[string]string{"key": "czNjcjN0MQ=="}, ""},
		{"equals sign in the name", map[string]string{"key=s3cr3t": ""}, badName},
		{"comma in the name", map[string]string{"a,key": "7"}, badName},
	}
	fakeKeadm(t, "echo '"+keadmset.EqualsSignHelp+"'")
	h := &configUpdateJobActionHandler{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			specser := &cachedSpecSerializer{spec: &operationsv1alpha2.ConfigUpdateJobSpec{UpdateFields: c.fields}}
			err := h.checkItems(context.Background(), "job", "node", specser).Error()
			if c.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, c.want)
		})
	}
}

func TestCheckEqualsSignNeedsNewKeadm(t *testing.T) {
	cases := []struct {
		name   string
		script string
		value  string
		want   string
	}{
		{"old keadm", "echo 'Set values on the command line'", "s3cr3t=",
			"a value has an equals sign, which needs a newer keadm on the node"},
		{"help fails", "exit 1", "s3cr3t=", "failed to get the help of keadm config-update, err: exit status 1"},
		{"no equals sign", "exit 1", "abc", ""},
	}
	h := &configUpdateJobActionHandler{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakeKeadm(t, c.script)
			specser := &cachedSpecSerializer{spec: &operationsv1alpha2.ConfigUpdateJobSpec{
				UpdateFields: map[string]string{"key": c.value}}}
			err := h.checkItems(context.Background(), "job", "node", specser).Error()
			if c.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, c.want)
		})
	}
}
