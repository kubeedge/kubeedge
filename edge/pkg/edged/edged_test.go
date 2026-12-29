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
	"fmt"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/kubernetes/pkg/kubelet/config"
	kubelettypes "k8s.io/kubernetes/pkg/kubelet/types"
	kubeletutil "k8s.io/kubernetes/pkg/kubelet/util"

	"github.com/kubeedge/beehive/pkg/core/model"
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

	e := &edged{
		nodeName:       testNodeName,
		heldPodUpdates: make(map[string][]kubelettypes.PodUpdate),
	}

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

	e := &edged{
		nodeName:       testNodeName,
		heldPodUpdates: make(map[string][]kubelettypes.PodUpdate),
	}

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

// TestDeletingHeldPodDropsItsHeldUpdates makes sure the held updates of a deleted pod are
// forgotten, so unholding a new pod with the same name doesn't replay the deleted pod to kubelet.
func TestDeletingHeldPodDropsItsHeldUpdates(t *testing.T) {
	updatesChan := make(chan interface{}, 10)
	e := &edged{
		nodeName:       testNodeName,
		heldPodUpdates: make(map[string][]kubelettypes.PodUpdate),
	}

	oldPod := newTestPod("default", "web-0", "uid-1", v1.PodPending, true)
	if err := e.handlePodListFromMetaManager(marshalPodList(t, oldPod), updatesChan); err != nil {
		t.Fatalf("handlePodListFromMetaManager failed: %v", err)
	}
	if len(e.heldPodUpdates["default/web-0"]) != 1 {
		t.Fatalf("expected web-0 to be held, got %v", e.heldPodUpdates)
	}

	content, err := json.Marshal(oldPod)
	if err != nil {
		t.Fatalf("failed to marshal pod: %v", err)
	}
	if err := e.handlePod(model.DeleteOperation, content, updatesChan); err != nil {
		t.Fatalf("handlePod(delete) failed: %v", err)
	}
	if held, exists := e.heldPodUpdates["default/web-0"]; exists {
		t.Fatalf("the deleted pod's held updates are still cached: %d update(s)", len(held))
	}

	newPod := newTestPod("default", "web-0", "uid-2", v1.PodPending, true)
	if err := e.handlePodListFromMetaManager(marshalPodList(t, newPod), updatesChan); err != nil {
		t.Fatalf("handlePodListFromMetaManager failed: %v", err)
	}
	held := e.heldPodUpdates["default/web-0"]
	if len(held) != 1 || held[0].Pods[0].UID != newPod.UID {
		t.Fatalf("expected only the new pod to be held, got %d update(s)", len(held))
	}
}

// TestDeletingEarlierPodKeepsHeldUpdatesOfNewPod makes sure a late delete of an earlier pod with
// the same name leaves the updates held for the current pod alone.
func TestDeletingEarlierPodKeepsHeldUpdatesOfNewPod(t *testing.T) {
	updatesChan := make(chan interface{}, 10)
	e := &edged{
		nodeName:       testNodeName,
		heldPodUpdates: make(map[string][]kubelettypes.PodUpdate),
	}

	newPod := newTestPod("default", "web-0", "uid-2", v1.PodPending, true)
	if err := e.handlePodListFromMetaManager(marshalPodList(t, newPod), updatesChan); err != nil {
		t.Fatalf("handlePodListFromMetaManager failed: %v", err)
	}

	content, err := json.Marshal(newTestPod("default", "web-0", "uid-1", v1.PodPending, true))
	if err != nil {
		t.Fatalf("failed to marshal pod: %v", err)
	}
	if err := e.handlePod(model.DeleteOperation, content, updatesChan); err != nil {
		t.Fatalf("handlePod(delete) failed: %v", err)
	}

	held := e.heldPodUpdates["default/web-0"]
	if len(held) != 1 || held[0].Pods[0].UID != newPod.UID {
		t.Fatalf("expected the new pod to stay held, got %d update(s)", len(held))
	}
}
