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
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/tools/record"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
	critest "k8s.io/cri-api/pkg/apis/testing"
	"k8s.io/kubernetes/pkg/kubelet"
	"k8s.io/kubernetes/pkg/kubelet/config"
	kubelettypes "k8s.io/kubernetes/pkg/kubelet/types"
	kubeletutil "k8s.io/kubernetes/pkg/kubelet/util"

	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	metaclient "github.com/kubeedge/kubeedge/edge/pkg/metamanager/client"
)

const testNodeName = "test-node"

func newTestPod(namespace, name, uid string, phase v1.PodPhase, hold bool) v1.Pod {
	pod := v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
			UID:       types.UID(uid),
		},
		Spec: v1.PodSpec{
			NodeName: testNodeName,
			Containers: []v1.Container{{
				Name:  "c",
				Image: "busybox",
			}},
		},
		Status: v1.PodStatus{Phase: phase},
	}
	if hold {
		pod.Annotations = map[string]string{holdUpgradeLabel: "true"}
	}
	return pod
}

func marshalPodList(t *testing.T, pods ...v1.Pod) []byte {
	t.Helper()

	lists := make([]string, 0, len(pods))
	for _, pod := range pods {
		data, err := json.Marshal(pod)
		if err != nil {
			t.Fatalf("failed to marshal pod %s/%s: %v", pod.Namespace, pod.Name, err)
		}
		lists = append(lists, string(data))
	}

	content, err := json.Marshal(lists)
	if err != nil {
		t.Fatalf("failed to marshal pod list: %v", err)
	}
	return content
}

// TestHandlePodListFromMetaManagerHoldsPodAsUpdate makes sure a held pod is kept out of the
// pod list snapshot and is queued as an UPDATE, like the holdUpgrade path does.
func TestHandlePodListFromMetaManagerHoldsPodAsUpdate(t *testing.T) {
	heldPod := newTestPod("default", "held", "held-uid", v1.PodPending, true)
	runningPod := newTestPod("default", "running", "running-uid", v1.PodRunning, false)
	otherNodePod := newTestPod("default", "other", "other-uid", v1.PodRunning, false)
	otherNodePod.Spec.NodeName = "another-node"

	e, _ := newTestEdgedWith()

	updatesChan := make(chan interface{}, 1)
	if err := e.handlePodListFromMetaManager(marshalPodList(t, heldPod, runningPod, otherNodePod), updatesChan); err != nil {
		t.Fatalf("handlePodListFromMetaManager failed: %v", err)
	}

	update := (<-updatesChan).(kubelettypes.PodUpdate)
	if update.Op != kubelettypes.SET {
		t.Errorf("expected the pod list to be sent as SET, got %s", opName(update.Op))
	}
	if len(update.Pods) != 1 || update.Pods[0].Name != runningPod.Name {
		t.Errorf("expected the pod list to contain only %q, got %v", runningPod.Name, podNames(update.Pods))
	}

	held, exists := e.heldPodUpdates["default/held"]
	if !exists {
		t.Fatal("expected the held pod to be cached in heldPodUpdates")
	}
	if len(held) != 1 {
		t.Fatalf("expected 1 held update, got %d", len(held))
	}
	if held[0].Op != kubelettypes.UPDATE {
		t.Errorf("expected the held pod to be queued as UPDATE, got %s, kubelet reads a SET as the full pod list of the source", opName(held[0].Op))
	}
	if held[0].Source != kubelettypes.ApiserverSource {
		t.Errorf("expected source %q, got %q", kubelettypes.ApiserverSource, held[0].Source)
	}
	if len(held[0].Pods) != 1 || held[0].Pods[0].Name != heldPod.Name {
		t.Errorf("expected the held update to carry %q, got %v", heldPod.Name, podNames(held[0].Pods))
	}
}

// TestUnholdHeldPodFromPodListKeepsOtherPods replays a held pod through kubelet's PodConfig,
// the way the unhold-upgrade path does, and makes sure the pods already known to kubelet are
// not removed while the held pod is still delivered.
func TestUnholdHeldPodFromPodListKeepsOtherPods(t *testing.T) {
	heldPod := newTestPod("default", "held", "held-uid", v1.PodPending, true)
	runningPod := newTestPod("default", "running", "running-uid", v1.PodRunning, false)

	podCfg := config.NewPodConfig(config.PodConfigNotificationIncremental,
		record.NewFakeRecorder(100), kubeletutil.NewPodStartupLatencyTracker())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rawUpdateChan := podCfg.Channel(ctx, kubelettypes.ApiserverSource)

	e, _ := newTestEdgedWith()

	if err := e.handlePodListFromMetaManager(marshalPodList(t, heldPod, runningPod), rawUpdateChan); err != nil {
		t.Fatalf("handlePodListFromMetaManager failed: %v", err)
	}

	add := receivePodUpdate(t, podCfg)
	if add.Op != kubelettypes.ADD || len(add.Pods) != 1 || add.Pods[0].Name != runningPod.Name {
		t.Fatalf("expected %q to be added, got %s with pods %v", runningPod.Name, opName(add.Op), podNames(add.Pods))
	}

	// Replay the held pod, as the unhold-upgrade path in syncPod does.
	for _, update := range e.heldPodUpdates["default/held"] {
		rawUpdateChan <- update
	}

	replayed := receivePodUpdate(t, podCfg)
	if replayed.Op == kubelettypes.REMOVE {
		t.Fatalf("replaying the held pod removed pods %v", podNames(replayed.Pods))
	}
	if replayed.Op != kubelettypes.ADD {
		t.Fatalf("expected the replayed held pod to be added, got %s", opName(replayed.Op))
	}
	if len(replayed.Pods) != 1 || replayed.Pods[0].Name != heldPod.Name {
		t.Fatalf("expected the replay to carry %q, got %v", heldPod.Name, podNames(replayed.Pods))
	}

	if extra := receiveNoPodUpdate(t, podCfg); extra != nil {
		t.Fatalf("unexpected extra update after the replay: %s with pods %v", opName(extra.Op), podNames(extra.Pods))
	}
}

func receivePodUpdate(t *testing.T, podCfg *config.PodConfig) kubelettypes.PodUpdate {
	t.Helper()

	select {
	case update := <-podCfg.Updates():
		return update
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a pod update")
		return kubelettypes.PodUpdate{}
	}
}

func receiveNoPodUpdate(t *testing.T, podCfg *config.PodConfig) *kubelettypes.PodUpdate {
	t.Helper()

	select {
	case update := <-podCfg.Updates():
		return &update
	case <-time.After(time.Second):
		return nil
	}
}

func opName(op kubelettypes.PodOperation) string {
	switch op {
	case kubelettypes.SET:
		return "SET"
	case kubelettypes.ADD:
		return "ADD"
	case kubelettypes.DELETE:
		return "DELETE"
	case kubelettypes.REMOVE:
		return "REMOVE"
	case kubelettypes.UPDATE:
		return "UPDATE"
	case kubelettypes.RECONCILE:
		return "RECONCILE"
	default:
		return fmt.Sprintf("PodOperation(%d)", op)
	}
}

func podNames(pods []*v1.Pod) []string {
	names := make([]string, 0, len(pods))
	for _, pod := range pods {
		names = append(names, pod.Namespace+"/"+pod.Name)
	}
	return names
}

func newTestSandbox(uid, source string, state runtimeapi.PodSandboxState) *critest.FakePodSandbox {
	return &critest.FakePodSandbox{PodSandboxStatus: runtimeapi.PodSandboxStatus{
		Id:          uid,
		State:       state,
		Metadata:    &runtimeapi.PodSandboxMetadata{Namespace: "default", Name: "name-" + uid, Uid: uid},
		Annotations: map[string]string{kubelettypes.ConfigSourceAnnotationKey: source},
	}}
}

// newTestEdgedWith returns an edged that is not to fetch pods, on a node with these sandboxes.
func newTestEdgedWith(sandboxes ...*critest.FakePodSandbox) (*edged, *critest.FakeRuntimeService) {
	runtime := critest.NewFakeRuntimeService()
	runtime.SetFakeSandboxes(sandboxes)
	e := &edged{
		nodeName:       testNodeName,
		heldPodUpdates: make(map[string][]kubelettypes.PodUpdate),
		KubeletDeps:    &kubelet.Dependencies{RemoteRuntimeService: runtime},
	}
	e.fetchingPods.Store(true)
	return e, runtime
}

// TestPodListLacksRunningPods: while the pod list lacks a pod that runs on the node, the kubelet
// gets the listed pods, but must not take them for all there are.
func TestPodListLacksRunningPods(t *testing.T) {
	const ready, notReady = runtimeapi.PodSandboxState_SANDBOX_READY, runtimeapi.PodSandboxState_SANDBOX_NOTREADY
	a := newTestPod("default", "a", "uid-a", v1.PodRunning, false)
	b := newTestPod("default", "b", "uid-b", v1.PodRunning, false)
	runningA, runningB := newTestSandbox("uid-a", "api", ready), newTestSandbox("uid-b", "api", ready)
	recreatedA := newTestPod("default", "name-uid-a", "uid-new", v1.PodRunning, false)
	type sandboxes = []*critest.FakePodSandbox
	waited := func(waited, sinceCheck time.Duration, connected bool) func(*edged, *critest.FakeRuntimeService) {
		return func(e *edged, _ *critest.FakeRuntimeService) {
			e.podListWaited, e.podListChecked = waited, time.Now().Add(-sinceCheck)
			cloudconnection.SetConnected(connected)
		}
	}

	for _, tc := range []struct {
		name    string
		running sandboxes
		listed  []v1.Pod
		prepare func(*edged, *critest.FakeRuntimeService)
		want    kubelettypes.PodOperation
		left    int  // listed pods that are not passed on
		none    bool // nothing is passed on
	}{
		{name: "node without pods", want: kubelettypes.SET},
		{name: "all listed", running: sandboxes{runningA}, listed: []v1.Pod{a, b}, want: kubelettypes.SET},
		{name: "empty database", running: sandboxes{runningA}, want: kubelettypes.UPDATE},
		{name: "one pod missing", running: sandboxes{runningA, runningB}, listed: []v1.Pod{a}, want: kubelettypes.UPDATE},
		{name: "another pod of the same name listed", running: sandboxes{runningA}, want: kubelettypes.UPDATE, left: 1,
			listed: []v1.Pod{recreatedA, b}},
		{name: "another pod of the same name as a gone one", running: sandboxes{runningA, runningB}, want: kubelettypes.UPDATE, left: 1,
			listed:  []v1.Pod{recreatedA},
			prepare: func(e *edged, _ *critest.FakeRuntimeService) { e.gonePods.Store("uid-a", nil) }},
		{name: "after a reboot", running: sandboxes{newTestSandbox("uid-a", "api", notReady)}, want: kubelettypes.SET},
		{name: "static pod", running: sandboxes{newTestSandbox("uid-a", "file", ready)}, want: kubelettypes.SET},
		{name: "timed out", running: sandboxes{runningA}, want: kubelettypes.SET, prepare: waited(podListTimeout-time.Second, 2*time.Second, true)},
		{name: "offline for long", running: sandboxes{runningA}, want: kubelettypes.UPDATE, prepare: waited(podListTimeout-time.Second, time.Hour, false)},
		{name: "gone from the cloud", running: sandboxes{runningA}, want: kubelettypes.SET,
			prepare: func(e *edged, _ *critest.FakeRuntimeService) { e.gonePods.Store("uid-a", nil) }},
		{name: "list was complete before", running: sandboxes{runningA}, want: kubelettypes.SET,
			prepare: func(e *edged, _ *critest.FakeRuntimeService) { e.podListComplete.Store(true) }},
		{name: "runtime does not answer", listed: []v1.Pod{a}, none: true,
			prepare: func(_ *edged, r *critest.FakeRuntimeService) {
				r.InjectError("ListPodSandbox", errors.New("no answer"))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { cloudconnection.SetConnected(false) })
			e, runtime := newTestEdgedWith(tc.running...)
			if tc.prepare != nil {
				tc.prepare(e, runtime)
			}
			updates := make(chan interface{}, 1)
			if err := e.handlePodListFromMetaManager(marshalPodList(t, tc.listed...), updates); err != nil {
				t.Fatal(err)
			}
			if tc.none {
				if len(updates) != 0 || e.podListComplete.Load() {
					t.Errorf("%d updates, podListComplete = %t, want none", len(updates), e.podListComplete.Load())
				}
				return
			}
			got := (<-updates).(kubelettypes.PodUpdate)
			if got.Op != tc.want || len(got.Pods) != len(tc.listed)-tc.left {
				t.Errorf("got %s with %v, want %s with %d pods", opName(got.Op), podNames(got.Pods), opName(tc.want), len(tc.listed)-tc.left)
			}
			if e.podListComplete.Load() != (tc.want == kubelettypes.SET) {
				t.Errorf("podListComplete = %t after %s", e.podListComplete.Load(), opName(got.Op))
			}
		})
	}
}

// TestPodUpdateWaitsForNamesake: until the pod list is complete, a pod from the cloud does not start
// next to a running pod of the same name.
func TestPodUpdateWaitsForNamesake(t *testing.T) {
	const ready = runtimeapi.PodSandboxState_SANDBOX_READY
	for _, tc := range []struct {
		name     string
		uid      types.UID
		complete bool
		noAnswer bool
		want     int
	}{
		{name: "another pod", uid: "uid-new"},
		{name: "the running pod", uid: "uid-a", want: 1},
		{name: "another pod after a complete list", uid: "uid-new", complete: true, want: 1},
		{name: "runtime does not answer", uid: "uid-a", noAnswer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, runtime := newTestEdgedWith(newTestSandbox("uid-a", "api", ready))
			e.podListComplete.Store(tc.complete)
			if tc.noAnswer {
				runtime.InjectError("ListPodSandbox", errors.New("no answer"))
			}
			content, err := json.Marshal(newTestPod("default", "name-uid-a", string(tc.uid), v1.PodPending, false))
			if err != nil {
				t.Fatal(err)
			}
			updates := make(chan interface{}, 1)
			if err := e.handlePod(model.InsertOperation, content, updates); err != nil {
				t.Fatal(err)
			}
			if len(updates) != tc.want {
				t.Errorf("got %d updates, want %d", len(updates), tc.want)
			}
		})
	}
}

// TestQueryPodsUntilComplete: a query without a usable answer is repeated.
func TestQueryPodsUntilComplete(t *testing.T) {
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	beehiveContext.AddModule(&common.ModuleInfo{ModuleName: modules.MetaManagerModuleName, ModuleType: common.MsgCtxTypeChannel})
	e, _ := newTestEdgedWith()
	done := make(chan struct{})
	go func() {
		e.queryPodsUntilComplete()
		close(done)
	}()
	for i := 0; i < 2; i++ {
		msg, err := beehiveContext.Receive(modules.MetaManagerModuleName)
		if err != nil || msg.GetOperation() != model.QueryOperation {
			t.Fatalf("got %v, err: %v", msg, err)
		}
	}
	e.podListComplete.Store(true)
	select {
	case <-done:
	case <-time.After(3 * podListRetryInterval):
		t.Error("still querying after the list is complete")
	}
}

// fakePods answers the patches by the name of the pod.
type fakePods struct {
	metaclient.PodsInterface
	errs map[string]error
}

func (f fakePods) Pods(string) metaclient.PodsInterface { return f }

func (f fakePods) Patch(name string, patch []byte) (*v1.Pod, error) {
	if want := fmt.Sprintf(`{"metadata":{"uid":"uid-%s"}}`, name); string(patch) != want {
		return nil, fmt.Errorf("got patch %s, want %s", patch, want)
	}
	return &v1.Pod{}, f.errs[name]
}

// TestFetchPods: only a pod that the cloud does not have, or has under another UID, is gone.
func TestFetchPods(t *testing.T) {
	pods, kind := schema.GroupResource{Resource: "pods"}, schema.GroupKind{Kind: "Pod"}
	// The errors are as a v1.34 API server gives them.
	errs := map[string]error{
		"kept":       nil,
		"deleted":    apierrors.NewNotFound(pods, "deleted"),
		"recreated":  apierrors.NewInvalid(kind, "recreated", field.ErrorList{field.Invalid(field.NewPath("metadata", "uid"), "uid-recreated", "field is immutable")}),
		"other-node": apierrors.NewForbidden(pods, "other-node", errors.New(`node "n1" can only update pod status for pods with spec.nodeName set to itself`)),
		"no-rights":  apierrors.NewForbidden(pods, "no-rights", errors.New(`User "system:node:n1" cannot patch resource "pods/status"`)),
		"invalid":    apierrors.NewInvalid(kind, "invalid", field.ErrorList{field.Invalid(field.NewPath("status"), "", "bad")}),
		"offline":    errors.New("connection lost"),
	}
	e := &edged{podClient: fakePods{errs: errs}}
	e.fetchingPods.Store(true)
	var missing []*runtimeapi.PodSandboxMetadata
	for name := range errs {
		missing = append(missing, &runtimeapi.PodSandboxMetadata{Namespace: "default", Name: name, Uid: "uid-" + name})
	}
	e.fetchPods(missing)
	gone := sets.New("deleted", "recreated", "other-node")
	for name := range errs {
		if _, got := e.gonePods.Load("uid-" + name); got != gone.Has(name) {
			t.Errorf("%s: gone = %t, want %t", name, got, gone.Has(name))
		}
	}
	if e.fetchingPods.Load() {
		t.Error("the next fetch is blocked")
	}
}

// TestPodListKeepsUnheldPod: the row of a released pod is still marked as held.
func TestPodListKeepsUnheldPod(t *testing.T) {
	e, _ := newTestEdgedWith()
	e.unheldPods = sets.New[types.UID]("uid-a")
	updates := make(chan interface{}, 1)
	if err := e.handlePodListFromMetaManager(marshalPodList(t, newTestPod("default", "a", "uid-a", v1.PodPending, true)), updates); err != nil {
		t.Fatal(err)
	}
	if got := (<-updates).(kubelettypes.PodUpdate); len(got.Pods) != 1 || len(e.heldPodUpdates) != 0 {
		t.Errorf("the pod is held again: %v", e.heldPodUpdates)
	}
}
