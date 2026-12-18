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

package edged

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/component-base/featuregate"
	critest "k8s.io/cri-api/pkg/apis/testing"
	kubeletoptions "k8s.io/kubernetes/cmd/kubelet/app/options"
	"k8s.io/kubernetes/pkg/kubelet"
	kubeletconfig "k8s.io/kubernetes/pkg/kubelet/apis/config"

	"github.com/kubeedge/beehive/pkg/core"
	edgedconfig "github.com/kubeedge/kubeedge/edge/pkg/edged/config"
	kefeatures "github.com/kubeedge/kubeedge/pkg/features"
)

const (
	childCaseEnv   = "EDGED_TEST_CHILD_CASE"
	childSocketEnv = "EDGED_TEST_CHILD_SOCKET"
)

// noRuntime is the part of the kubelet's start that fails when the container runtime
// does not answer: it leaves RemoteRuntimeService nil.
func noRuntime(s *kubeletoptions.KubeletServer, d *kubelet.Dependencies) error {
	return kubelet.PreInitRuntimeService(&s.KubeletConfiguration, d)
}

// lateError is a kubelet that fails after it created the CRI client.
func lateError(_ *kubeletoptions.KubeletServer, d *kubelet.Dependencies) error {
	d.RemoteRuntimeService = critest.NewFakeRuntimeService()
	return errors.New("late kubelet error")
}

var startCases = []struct {
	name          string
	moduleRestart bool
	kubelet       func(*kubeletoptions.KubeletServer, *kubelet.Dependencies) error
	exitCode      int
	want          []string
}{
	{"no runtime, moduleRestart off", false, noRuntime, 1,
		[]string{"Start edged failed, err: ", "validate CRI v1 runtime API", "the CRI client is not set up"}},
	{"no runtime, moduleRestart on", true, noRuntime, 0,
		[]string{"failed to start edged, err: ", "validate CRI v1 runtime API", "the CRI client is not set up", "kubelet run 2"}},
	{"late error, moduleRestart off", false, lateError, 1,
		[]string{"Start edged failed, err: late kubelet error"}},
	{"late error, moduleRestart on", true, lateError, 0,
		[]string{"failed to start edged, err: late kubelet error", "kubelet run 2"}},
}

func newTestEdged(socket string) *edged {
	s := &kubeletoptions.KubeletServer{}
	s.KubeletConfiguration = kubeletconfig.KubeletConfiguration{
		ContainerRuntimeEndpoint: "unix://" + socket,
		RuntimeRequestTimeout:    metav1.Duration{Duration: 2 * time.Second},
		ReadOnlyPort:             1, // nothing listens there, so the kubelet never looks healthy
	}
	return &edged{KubeletServer: s, KubeletDeps: &kubelet.Dependencies{}, context: context.Background()}
}

// TestChildStart is the child process of TestStartFailure: beehive runs the real
// Start, and the process ends with code 0 once edged was started a second time.
func TestChildStart(t *testing.T) {
	name := os.Getenv(childCaseEnv)
	if name == "" {
		t.Skip("runs only as a child process")
	}
	for _, tc := range startCases {
		if tc.name != name {
			continue
		}
		if err := kefeatures.DefaultMutableFeatureGate.Set(fmt.Sprintf("moduleRestart=%t", tc.moduleRestart)); err != nil {
			t.Fatal(err)
		}
		runs := 0
		DefaultRunLiteKubelet = func(_ context.Context, s *kubeletoptions.KubeletServer, d *kubelet.Dependencies, _ featuregate.FeatureGate) error {
			runs++
			fmt.Printf("kubelet run %d\n", runs)
			if runs == 2 {
				os.Exit(0)
			}
			return tc.kubelet(s, d)
		}
		edgedconfig.Config.Enable = true
		core.Register(newTestEdged(os.Getenv(childSocketEnv)))
		core.StartModules()
		select {} // the parent's timeout ends a child whose edged stays down
	}
	t.Fatalf("no case %q", name)
}

// TestStartFailure runs each case in a child process, as a failed start ends the process.
func TestStartFailure(t *testing.T) {
	for _, tc := range startCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestChildStart$")
			cmd.Env = append(os.Environ(), childCaseEnv+"="+tc.name,
				childSocketEnv+"="+filepath.Join(t.TempDir(), "containerd.sock"))
			b, err := cmd.CombinedOutput()
			out := string(b)
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			if code := cmd.ProcessState.ExitCode(); code != tc.exitCode {
				t.Errorf("exit code = %d, want %d", code, tc.exitCode)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("the output lacks %q", want)
				}
			}
			if strings.Contains(out, "nil pointer dereference") {
				t.Error("nil pointer panic")
			}
			if t.Failed() {
				t.Logf("child output:\n%s", out)
			}
		})
	}
}

func TestCleanupContainersWithoutRuntimeService(_ *testing.T) {
	(&edged{KubeletDeps: &kubelet.Dependencies{}}).cleanupContainers()
	(&edged{}).cleanupContainers()
}

// TestKubeletHealthCheckStops: a kubelet that never gets healthy must not keep the
// check running after Start has returned.
func TestKubeletHealthCheckStops(t *testing.T) {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		kubeletHealthCheck(1, make(chan struct{}, 1), stop)
		close(done)
	}()
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the health check still runs")
	}
}
