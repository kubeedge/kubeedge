/*
Copyright 2016 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

@CHANGELOG
KubeEdge Authors: To create mini-kubelet for edge deployment scenario,
This file is derived from K8S Kubelet code with reduced set of methods
Changes done are
1. Package edged got some functions from "k8s.io/kubernetes/pkg/kubelet/kubelet.go"
and made some variant
*/

package edged

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/golang/protobuf/jsonpb"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
	"k8s.io/klog/v2"
	kubeletserver "k8s.io/kubernetes/cmd/kubelet/app"
	kubeletoptions "k8s.io/kubernetes/cmd/kubelet/app/options"
	"k8s.io/kubernetes/pkg/kubelet"
	kubeletconfig "k8s.io/kubernetes/pkg/kubelet/apis/config"
	"k8s.io/kubernetes/pkg/kubelet/config"
	"k8s.io/kubernetes/pkg/kubelet/nodestatus"
	kubelettypes "k8s.io/kubernetes/pkg/kubelet/types"
	csiplugin "k8s.io/kubernetes/pkg/volume/csi"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/beehive/pkg/core"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/common/constants"
	"github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	commonmsg "github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	edgedconfig "github.com/kubeedge/kubeedge/edge/pkg/edged/config"
	kubebridge "github.com/kubeedge/kubeedge/edge/pkg/edged/kubeclientbridge"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager"
	metaclient "github.com/kubeedge/kubeedge/edge/pkg/metamanager/client"
	kefeatures "github.com/kubeedge/kubeedge/pkg/features"
	"github.com/kubeedge/kubeedge/pkg/version"
)

// GetKubeletDeps returns a Dependencies suitable for lite kubelet being run.
type GetKubeletDeps func(
	s *kubeletoptions.KubeletServer,
	featureGate featuregate.FeatureGate) (*kubelet.Dependencies, error)

// RunLiteKubelet runs the specified lite kubelet with the given Dependencies.
type RunLiteKubelet func(
	ctx context.Context,
	s *kubeletoptions.KubeletServer,
	kubeDeps *kubelet.Dependencies,
	featureGate featuregate.FeatureGate) error

// DefaultKubeletDeps will only be changed when EdgeMark is enabled
var DefaultKubeletDeps GetKubeletDeps = kubeletserver.UnsecuredDependencies

// DefaultRunLiteKubelet will only be changed when EdgeMark is enabled
var DefaultRunLiteKubelet RunLiteKubelet = kubeletserver.Run

// edged is the main edged implementation.
type edged struct {
	enable         bool
	KubeletServer  *kubeletoptions.KubeletServer
	KubeletDeps    *kubelet.Dependencies
	FeatureGate    featuregate.FeatureGate
	context        context.Context
	nodeName       string
	namespace      string
	heldPodUpdates map[string][]kubelettypes.PodUpdate
	// unheldPods has the UIDs of released pods, which a list must not hold again.
	unheldPods sets.Set[types.UID]
	podClient  metaclient.PodsGetter

	// podListComplete is set once the kubelet has got a pod list as a SET.
	podListComplete atomic.Bool
	// podListChecked is when the pod list was last found incomplete, and podListWaited is how long
	// it has been so while the cloud was connected.
	podListChecked time.Time
	podListWaited  time.Duration
	// fetchingPods is set while fetchPods runs.
	fetchingPods atomic.Bool
	// gonePods has the UIDs of running pods that the cloud does not have any more.
	gonePods sync.Map
}

var _ core.Module = (*edged)(nil)

const holdUpgradeLabel = "edge.kubeedge.io/hold-upgrade"

const (
	// podListTimeout is how long the first pod list may lack pods that run on the node. Only time
	// with a connection to the cloud counts: offline they cannot be fetched, so they keep running.
	podListTimeout = 5 * time.Minute
	// podListRetryInterval is how often the pod list is read until it is complete.
	podListRetryInterval = 2 * time.Second
)

// Register register edged
func Register(e *v1alpha2.Edged) {
	edgedconfig.InitConfigure(e)
	edged, err := newEdged(e.Enable, e.HostnameOverride, e.RegisterNodeNamespace)
	if err != nil {
		klog.Errorf("init new edged error, %v", err)
		os.Exit(1)
	}
	core.Register(edged)
}

func (e *edged) Name() string {
	return modules.EdgedModuleName
}

func (e *edged) Group() string {
	return modules.EdgedGroup
}

// Enable indicates whether this module is enabled
func (e *edged) Enable() bool {
	return edgedconfig.Config.Enable
}

func (e *edged) RestartPolicy() *core.ModuleRestartPolicy {
	if !kefeatures.DefaultFeatureGate.Enabled(kefeatures.ModuleRestart) {
		return nil
	}
	return &core.ModuleRestartPolicy{
		RestartType:            core.RestartTypeOnFailure,
		IntervalTimeGrowthRate: 2.0,
	}
}

func (e *edged) Start() {
	klog.Info("Starting edged...")
	kubeletErrChan := make(chan error, 1)

	go func() {
		origOsExit := klog.OsExit
		klog.OsExit = func(code int) {
			klog.Flush()
			e.cleanupContainers()
			origOsExit(code)
		}
		defer func() { klog.OsExit = origOsExit }()

		err := DefaultRunLiteKubelet(e.context, e.KubeletServer, e.KubeletDeps, e.FeatureGate)
		if err != nil {
			if !kefeatures.DefaultFeatureGate.Enabled(kefeatures.ModuleRestart) {
				klog.Exitf("Start edged failed, err: %v", err)
			}
			kubeletErrChan <- err
		}
	}()

	defer e.cleanupContainers()

	kubeletReadyChan := make(chan struct{}, 1)
	go kubeletHealthCheck(e.KubeletServer.ReadOnlyPort, kubeletReadyChan)

	select {
	case <-beehiveContext.Done():
		klog.Warning("Stop sync pod")
		return
	case err := <-kubeletErrChan:
		klog.Errorf("Failed to start edged, err: %v", err)
		return
	case <-kubeletReadyChan:
		klog.Info("Start sync pod")
	}

	e.syncPod(e.KubeletDeps.PodConfig)
}

func (e *edged) cleanupContainers() {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Second)
	defer cancel()
	containers, err := e.KubeletDeps.RemoteRuntimeService.ListContainers(
		ctx, &runtimeapi.ContainerFilter{},
	)
	if err != nil {
		klog.Errorf("cleanupContainers: CRI ListContainers failed: %v", err)
		return
	}

	var toRemove []string
	for _, c := range containers {
		if _, ok := c.Labels["io.kubernetes.pod.name"]; !ok {
			continue
		}

		if c.State != runtimeapi.ContainerState_CONTAINER_RUNNING {
			toRemove = append(toRemove, c.GetId())
		}
	}

	if len(toRemove) == 0 {
		klog.Info("cleanupContainers: no non-running containers to remove")
		return
	}

	for _, id := range toRemove {
		klog.Infof("cleanupContainers: removed container %s", id)
		err := e.KubeletDeps.RemoteRuntimeService.RemoveContainer(ctx, id)
		if err != nil {
			klog.Errorf("cleanupContainers: removed container %s error:%v", id, err)
		}
	}
}

// newEdged creates new edged object and initialises it
func newEdged(enable bool, nodeName, namespace string) (*edged, error) {
	var ed *edged
	var err error
	if !enable {
		return &edged{
			enable:    enable,
			nodeName:  nodeName,
			namespace: namespace,
		}, nil
	}

	// initial kubelet config and flag
	var kubeletConfig kubeletconfig.KubeletConfiguration
	var kubeletFlags kubeletoptions.KubeletFlags
	err = edgedconfig.ConvertEdgedKubeletConfigurationToConfigKubeletConfiguration(edgedconfig.Config.TailoredKubeletConfig, &kubeletConfig, nil)
	if err != nil {
		klog.ErrorS(err, "Failed to convert kubelet config")
		return nil, fmt.Errorf("failed to construct kubelet configuration")
	}
	edgedconfig.ConvertConfigEdgedFlagToConfigKubeletFlag(&edgedconfig.Config.TailoredKubeletFlag, &kubeletFlags)

	// set feature gates from initial flags-based config
	if err := utilfeature.DefaultMutableFeatureGate.SetFromMap(kubeletConfig.FeatureGates); err != nil {
		return nil, fmt.Errorf("failed to set feature gates from initial flags-based config: %w", err)
	}

	// construct a KubeletServer from kubeletFlags and kubeletConfig
	kubeletServer := kubeletoptions.KubeletServer{
		KubeletFlags:         kubeletFlags,
		KubeletConfiguration: kubeletConfig,
	}

	// make directory for static pod
	if kubeletConfig.StaticPodPath != "" {
		if err := os.MkdirAll(kubeletConfig.StaticPodPath, os.ModePerm); err != nil {
			return nil, fmt.Errorf("create %s static pod path failed: %v", kubeletConfig.StaticPodPath, err)
		}
	} else {
		klog.ErrorS(err, "static pod path is nil!")
	}

	// set edged version
	nodestatus.KubeletVersion = fmt.Sprintf("%s-kubeedge-%s", constants.CurrentSupportK8sVersion, version.Get())

	// use kubeletServer to construct the default KubeletDeps
	kubeletDeps, err := DefaultKubeletDeps(&kubeletServer, utilfeature.DefaultFeatureGate)
	if err != nil {
		klog.ErrorS(err, "Failed to construct kubelet dependencies")
		return nil, fmt.Errorf("failed to construct kubelet dependencies")
	}
	MakeKubeClientBridge(kubeletDeps)

	// source of all configuration
	kubeletDeps.PodConfig = config.NewPodConfig(config.PodConfigNotificationIncremental, kubeletDeps.Recorder, kubeletDeps.PodStartupLatencyTracker)

	ed = &edged{
		enable:         true,
		context:        context.Background(),
		KubeletServer:  &kubeletServer,
		KubeletDeps:    kubeletDeps,
		FeatureGate:    utilfeature.DefaultFeatureGate,
		nodeName:       nodeName,
		namespace:      namespace,
		heldPodUpdates: make(map[string][]kubelettypes.PodUpdate),
		unheldPods:     sets.New[types.UID](),
		podClient:      metaclient.New(),
	}

	return ed, nil
}

func (e *edged) syncPod(podCfg *config.PodConfig) {
	// when starting, ask metamanager for the existing pods
	go e.queryPodsUntilComplete()
	// rawUpdateChan receives the update events from metamanager or edgecontroller
	rawUpdateChan := podCfg.Channel(beehiveContext.GetContext(), kubelettypes.ApiserverSource)

	for {
		select {
		case <-beehiveContext.Done():
			klog.Warning("Stop sync pod")
			return
		default:
		}
		result, err := beehiveContext.Receive(e.Name())
		if err != nil {
			klog.Errorf("failed to get pod: %v", err)
			continue
		}

		op := result.GetOperation()
		ns, resType, resID, err := commonmsg.ParseResourceEdge(result.GetResource(), op)
		if err != nil {
			klog.Errorf("failed to parse the Resource: %v", err)
			continue
		}

		content, err := result.GetContentData()
		if err != nil {
			klog.Errorf("get message content data failed: %v", err)
			continue
		}

		switch resType {
		case model.ResourceTypePod:
			if op == model.ResponseOperation && resID == "" && result.GetSource() == modules.MetaManagerModuleName {
				err := e.handlePodListFromMetaManager(content, rawUpdateChan)
				if err != nil {
					klog.Errorf("handle podList failed: %v", err)
					continue
				}
				podCfg.SetInitPodReady(e.podListComplete.Load())
			} else if op == model.ResponseOperation && resID == "" && result.GetSource() == metamanager.CloudControllerModel {
				err := e.handlePodListFromEdgeController(content, rawUpdateChan)
				if err != nil {
					klog.Errorf("handle podList failed: %v", err)
					continue
				}
				e.podListComplete.Store(true)
				podCfg.SetInitPodReady(true)
			} else if op == model.UnholdUpgradeOperation {
				key := fmt.Sprintf("%s/%s", ns, resID)
				if updates, exists := e.heldPodUpdates[key]; exists {
					klog.V(4).Infof("Unholding pod upgrade: %s", key)
					for _, update := range updates {
						e.unheldPods.Insert(update.Pods[0].UID)
						e.sendUpdate(update.Pods, rawUpdateChan)
					}
					delete(e.heldPodUpdates, key)
				} else {
					klog.V(4).Infof("No held updates found for pod %s", key)
				}
				continue
			} else {
				err = e.handlePod(op, content, rawUpdateChan)
				if err != nil {
					klog.Errorf("handle pod failed: %v", err)
					continue
				}
			}
		case constants.CSIResourceTypeVolume:
			klog.Infof("volume operation type: %s", op)
			res, err := e.handleVolume(op, content)
			if err != nil {
				klog.Errorf("handle volume failed: %v", err)
			} else {
				resp := result.NewRespByMessage(&result, res)
				beehiveContext.SendResp(*resp)
			}
		default:
			klog.Errorf("resType is not pod or volume: resType is %s", resType)
			continue
		}
	}
}

// queryPods asks metamanager for the pods in the local database.
func (e *edged) queryPods() {
	info := model.NewMessage("").BuildRouter(e.Name(), e.Group(), e.namespace+"/"+model.ResourceTypePod,
		model.QueryOperation)
	beehiveContext.Send(modules.MetaManagerModuleName, *info)
}

// queryPodsUntilComplete repeats the query, as it may fail and as the list may lack running pods.
func (e *edged) queryPodsUntilComplete() {
	for !e.podListComplete.Load() {
		e.queryPods()
		select {
		case <-beehiveContext.Done():
			return
		case <-time.After(podListRetryInterval):
		}
	}
}

// MakeKubeClientBridge make kubeclient bridge to replace kubeclient with metaclient
func MakeKubeClientBridge(kubeletDeps *kubelet.Dependencies) {
	client := kubebridge.NewSimpleClientset(metaclient.New())

	kubeletDeps.KubeClient = client
	kubeletDeps.HeartbeatClient = client
	if edgedconfig.Config.ReportEvent {
		kubeletDeps.EventClient = client.CoreV1()
	} else {
		kubeletDeps.EventClient = nil
	}
}

func (e *edged) handlePod(op string, content []byte, updatesChan chan<- interface{}) (err error) {
	var pod v1.Pod
	err = json.Unmarshal(content, &pod)
	if err != nil {
		return err
	}

	// When the edge node is offline and the pod in the node is deleted forcefully,
	// and then we make the node online, We do not have the pod full information
	// because the pod is deleted from the kube apiServer, then the syncController
	// will send a message with the pod name, namespace and UID, so we can not filter
	// pod according to the node name. So in this scenario, we query metadata from edge
	// database and use func handlePodListFromMetaManager to sync with Kubelet.
	if op == model.DeleteOperation && reflect.DeepEqual(pod.Spec, v1.PodSpec{}) {
		e.queryPods()
		return nil
	}

	var pods []*v1.Pod
	pods = append(pods, &pod)

	if filterPodByNodeName(&pod, e.nodeName) {
		var podOp kubelettypes.PodOperation
		switch op {
		case model.InsertOperation:
			klog.V(4).InfoS("Receive message of add pods", "operation", op, "pods", klog.KObjSlice(pods))
			podOp = kubelettypes.UPDATE
		case model.UpdateOperation:
			klog.V(4).InfoS("Receive message of update pods", "operation", op, "pods", klog.KObjSlice(pods))

			hold, err := e.holdUpgrade(&pod)
			if err != nil {
				return err
			}
			if hold {
				return nil
			}

			podOp = kubelettypes.UPDATE
		case model.DeleteOperation:
			klog.V(4).InfoS("Receive message of deleting pods", "pods", klog.KObjSlice(pods))
			podOp = kubelettypes.REMOVE
		}
		if podOp == kubelettypes.UPDATE {
			e.sendUpdate(pods, updatesChan)
			return nil
		}
		updates := &kubelettypes.PodUpdate{Op: podOp, Pods: pods, Source: kubelettypes.ApiserverSource}
		updatesChan <- *updates
	}

	return nil
}

func (e *edged) holdUpgrade(pod *v1.Pod) (bool, error) {
	if pod.DeletionTimestamp != nil {
		return false, nil
	}

	if pod.Annotations[holdUpgradeLabel] != "true" {
		return false, nil
	}

	if pod.Status.Phase != v1.PodPending {
		return false, nil
	}

	klog.V(4).InfoS("Holding pod upgrade due to hold-upgrade annotation", "pod", klog.KObj(pod))

	v := kubelettypes.PodUpdate{
		Op:     kubelettypes.UPDATE,
		Pods:   []*v1.Pod{pod},
		Source: kubelettypes.ApiserverSource,
	}

	key := fmt.Sprintf("%s/%s", pod.Namespace, pod.Name)
	e.heldPodUpdates[key] = append(e.heldPodUpdates[key], v)

	klog.V(4).InfoS("Pod update held and cached", "pod", klog.KObj(pod))
	return true, e.updateHeldUpgradeCondition(pod)
}

func (e *edged) updateHeldUpgradeCondition(pod *v1.Pod) error {
	patch := struct {
		Status struct {
			Conditions []v1.PodCondition `json:"conditions"`
		} `json:"status"`
	}{
		Status: struct {
			Conditions []v1.PodCondition `json:"conditions"`
		}{
			Conditions: []v1.PodCondition{
				{
					Type:               "HeldUpgrade",
					Status:             v1.ConditionTrue,
					Reason:             "HoldUpgradeEnabled",
					Message:            "Upgrade is currently held due to edge-hold-upgrade annotation",
					LastTransitionTime: metav1.Now(),
				},
			},
		},
	}

	content, err := json.Marshal(patch)
	if err != nil {
		klog.Errorf("Failed to marshal patch for Pod %s/%s: %v", pod.Namespace, pod.Name, err)
		return fmt.Errorf("failed to marshal patch: %v", err)
	}

	klog.V(4).Infof("Generated patch for Pod %s/%s, length: %d, content: %s", pod.Namespace, pod.Name, len(content), string(content))

	resource := fmt.Sprintf("%s/%s/%s", pod.Namespace, model.ResourceTypePodPatch, pod.Name)

	msg := model.NewMessage("").
		BuildRouter(e.Name(), modules.MetaGroup, resource, model.PatchOperation).
		FillBody(string(content))

	klog.V(4).Infof("Sending status update for Pod %s/%s to edged, msgID: %s", pod.Namespace, pod.Name, msg.GetID())
	beehiveContext.Send(modules.MetaManagerModuleName, *msg)

	return nil
}

func (e *edged) handlePodListFromMetaManager(content []byte, updatesChan chan<- interface{}) (err error) {
	var lists []string
	err = json.Unmarshal(content, &lists)
	if err != nil {
		return err
	}

	var pods []*v1.Pod
	listed := sets.New[string]()
	for _, list := range lists {
		var pod v1.Pod
		err = json.Unmarshal([]byte(list), &pod)
		if err != nil {
			return err
		}

		if filterPodByNodeName(&pod, e.nodeName) {
			listed.Insert(string(pod.UID))
			if pod.Annotations[holdUpgradeLabel] == "true" && pod.Status.Phase == v1.PodPending && !e.unheldPods.Has(pod.UID) {
				key := fmt.Sprintf("%s/%s", pod.Namespace, pod.Name)
				// Not appended: the row is the pod's latest state, and the list may be read again.
				e.heldPodUpdates[key] = []kubelettypes.PodUpdate{{Op: kubelettypes.UPDATE, Pods: []*v1.Pod{&pod}, Source: kubelettypes.ApiserverSource}}
				continue
			}

			pods = append(pods, &pod)
		}
	}

	if !e.podListComplete.Load() {
		running, err := e.runningPods()
		if e.waitForRunningPods(running, listed, err) {
			if err == nil {
				// An UPDATE starts the pods of the list, but the kubelet does not take them for all there are.
				updatesChan <- kubelettypes.PodUpdate{Op: kubelettypes.UPDATE, Pods: withoutNamesakes(pods, running), Source: kubelettypes.ApiserverSource}
			}
			return nil
		}
		e.podListComplete.Store(true)
	}
	updates := &kubelettypes.PodUpdate{Op: kubelettypes.SET, Pods: pods, Source: kubelettypes.ApiserverSource}
	updatesChan <- *updates

	return nil
}

// sendUpdate passes the pods on as an UPDATE. Until the pod list is complete it leaves out those
// that must not start yet: they are in the local database, so a later list has them.
func (e *edged) sendUpdate(pods []*v1.Pod, updatesChan chan<- interface{}) {
	if !e.podListComplete.Load() {
		running, err := e.runningPods()
		if err != nil {
			klog.Warningf("Leave pods %v to the next pod list, failed to list the running ones: %v", klog.KObjSlice(pods), err)
			return
		}
		if pods = withoutNamesakes(pods, running); len(pods) == 0 {
			return
		}
	}
	updatesChan <- kubelettypes.PodUpdate{Op: kubelettypes.UPDATE, Pods: pods, Source: kubelettypes.ApiserverSource}
}

// withoutNamesakes leaves out the pods that would start next to a running pod of the same name.
// The kubelet stops that one only once it has the complete list.
func withoutNamesakes(pods []*v1.Pod, running []*runtimeapi.PodSandboxMetadata) []*v1.Pod {
	return slices.DeleteFunc(slices.Clone(pods), func(pod *v1.Pod) bool {
		return slices.ContainsFunc(running, func(m *runtimeapi.PodSandboxMetadata) bool {
			return m.Namespace == pod.Namespace && m.Name == pod.Name && m.Uid != string(pod.UID)
		})
	})
}

// waitForRunningPods reports whether the pod list has to wait for pods that run on the node but
// are not in it, as after the loss of the local database: the kubelet would kill them and unmount
// their volumes. It fetches them from the cloud, and gives up after podListTimeout.
// err is the one of listing the running pods.
func (e *edged) waitForRunningPods(running []*runtimeapi.PodSandboxMetadata, listed sets.Set[string], err error) bool {
	var missing []*runtimeapi.PodSandboxMetadata
	for _, m := range running {
		if _, gone := e.gonePods.Load(m.Uid); !gone && !listed.Has(m.Uid) {
			missing = append(missing, m)
		}
	}
	if err == nil && len(missing) == 0 {
		return false
	}
	now, connected := time.Now(), cloudconnection.IsConnected()
	if e.podListChecked.IsZero() {
		klog.Warningf("The local database lacks pods that run on this node, fetching them: %v, err: %v", missing, err)
	} else if connected {
		e.podListWaited += now.Sub(e.podListChecked)
	}
	e.podListChecked = now
	if e.podListWaited > podListTimeout {
		klog.Warningf("Could not fetch these running pods within %v, they will be stopped: %v, err: %v", podListTimeout, missing, err)
		return false
	}
	if connected && len(missing) > 0 && e.fetchingPods.CompareAndSwap(false, true) {
		go e.fetchPods(missing)
	}
	return true
}

// runningPods returns the pods from the API server that run on the node.
func (e *edged) runningPods() ([]*runtimeapi.PodSandboxMetadata, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sandboxes, err := e.KubeletDeps.RemoteRuntimeService.ListPodSandbox(ctx, &runtimeapi.PodSandboxFilter{
		State: &runtimeapi.PodSandboxStateValue{State: runtimeapi.PodSandboxState_SANDBOX_READY},
	})
	if err != nil {
		return nil, err
	}
	var running []*runtimeapi.PodSandboxMetadata
	for _, s := range sandboxes {
		// Only a pod of a kubelet has the annotation, and a static pod is not in the database.
		if s.Annotations[kubelettypes.ConfigSourceAnnotationKey] == kubelettypes.ApiserverSource {
			running = append(running, s.Metadata)
		}
	}
	return running, nil
}

// fetchPods gets the pods from the cloud into the local database, where the next pod list finds them.
// The cloud does not send them by itself, as it takes them for delivered. A patch without changes is
// the request that returns the pod. It names the UID, so that the API server refuses it for a newer
// pod of the same name, which may run on another node.
func (e *edged) fetchPods(missing []*runtimeapi.PodSandboxMetadata) {
	defer e.fetchingPods.Store(false)
	var wg sync.WaitGroup
	for _, m := range missing {
		// In parallel, as a request without an answer blocks for a minute.
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.podClient.Pods(m.Namespace).Patch(m.Name, []byte(fmt.Sprintf(`{"metadata":{"uid":%q}}`, m.Uid)))
			if isPodGone(err) {
				klog.Infof("Running pod %s/%s with UID %s is not in the cloud any more: %v", m.Namespace, m.Name, m.Uid, err)
				e.gonePods.Store(m.Uid, nil)
			} else if err != nil {
				klog.Warningf("Failed to fetch running pod %s/%s: %v", m.Namespace, m.Name, err)
			}
		}()
	}
	wg.Wait()
}

// isPodGone tells from the error of a patch with the pod's UID that this pod does not exist any more.
func isPodGone(err error) bool {
	switch {
	case apierrors.IsNotFound(err):
		return true
	case apierrors.IsInvalid(err):
		// The name belongs to a pod with another UID.
		var status apierrors.APIStatus
		return errors.As(err, &status) && status.Status().Details != nil &&
			slices.ContainsFunc(status.Status().Details.Causes, func(c metav1.StatusCause) bool { return c.Field == "metadata.uid" })
	case apierrors.IsForbidden(err):
		// The name belongs to a pod on another node: the answer of the NodeRestriction admission plugin
		// when cloudcore acts as the node's user. Any other refusal says nothing about the pod.
		return strings.Contains(err.Error(), "spec.nodeName")
	}
	return false
}

func (e *edged) handlePodListFromEdgeController(content []byte, updatesChan chan<- interface{}) (err error) {
	var podLists []v1.Pod
	var pods []*v1.Pod
	if err := json.Unmarshal(content, &podLists); err != nil {
		return err
	}

	for _, pod := range podLists {
		if filterPodByNodeName(&pod, e.nodeName) {
			pods = append(pods, &pod)
		}
	}
	updates := &kubelettypes.PodUpdate{Op: kubelettypes.SET, Pods: pods, Source: kubelettypes.ApiserverSource}
	updatesChan <- *updates

	return nil
}

func (e *edged) handleVolume(op string, content []byte) (interface{}, error) {
	switch op {
	case constants.CSIOperationTypeCreateVolume:
		return e.createVolume(content)
	case constants.CSIOperationTypeDeleteVolume:
		return e.deleteVolume(content)
	case constants.CSIOperationTypeControllerPublishVolume:
		return e.controllerPublishVolume(content)
	case constants.CSIOperationTypeControllerUnpublishVolume:
		return e.controllerUnpublishVolume(content)
	}
	return nil, nil
}

func (e *edged) createVolume(content []byte) (interface{}, error) {
	req := &csi.CreateVolumeRequest{}
	err := jsonpb.Unmarshal(bytes.NewReader(content), req)
	if err != nil {
		klog.Errorf("unmarshal create volume req error: %v", err)
		return nil, err
	}

	klog.V(4).Infof("start create volume: %s", req.Name)
	ctl := csiplugin.NewController()
	res, err := ctl.CreateVolume(req)
	if err != nil {
		klog.Errorf("create volume error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("end create volume: %s result: %v", req.Name, res)
	return res, nil
}

func (e *edged) deleteVolume(content []byte) (interface{}, error) {
	req := &csi.DeleteVolumeRequest{}
	err := jsonpb.Unmarshal(bytes.NewReader(content), req)
	if err != nil {
		klog.Errorf("unmarshal delete volume req error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("start delete volume: %s", req.VolumeId)
	ctl := csiplugin.NewController()
	res, err := ctl.DeleteVolume(req)
	if err != nil {
		klog.Errorf("delete volume error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("end delete volume: %s result: %v", req.VolumeId, res)
	return res, nil
}

func (e *edged) controllerPublishVolume(content []byte) (interface{}, error) {
	req := &csi.ControllerPublishVolumeRequest{}
	err := jsonpb.Unmarshal(bytes.NewReader(content), req)
	if err != nil {
		klog.Errorf("unmarshal controller publish volume req error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("start controller publish volume: %s", req.VolumeId)
	ctl := csiplugin.NewController()
	res, err := ctl.ControllerPublishVolume(req)
	if err != nil {
		klog.Errorf("controller publish volume error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("end controller publish volume:: %s result: %v", req.VolumeId, res)
	return res, nil
}

func (e *edged) controllerUnpublishVolume(content []byte) (interface{}, error) {
	req := &csi.ControllerUnpublishVolumeRequest{}
	err := jsonpb.Unmarshal(bytes.NewReader(content), req)
	if err != nil {
		klog.Errorf("unmarshal controller publish volume req error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("start controller unpublish volume: %s", req.VolumeId)
	ctl := csiplugin.NewController()
	res, err := ctl.ControllerUnpublishVolume(req)
	if err != nil {
		klog.Errorf("controller unpublish volume error: %v", err)
		return nil, err
	}
	klog.V(4).Infof("end controller unpublish volume:: %s result: %v", req.VolumeId, res)
	return res, nil
}

func filterPodByNodeName(pod *v1.Pod, nodeName string) bool {
	return pod.Spec.NodeName == nodeName
}

func kubeletHealthCheck(port int32, kubeletReadyChan chan struct{}) {
	url := fmt.Sprintf("http://localhost:%d/healthz/syncloop", port)
	for {
		resp, err := http.Get(url)
		if err != nil {
			klog.Warningf("failed to get kubelet healthz syncloop, err: %v", err)
			time.Sleep(50 * time.Millisecond)
			continue
		}

		statusCode := resp.StatusCode
		err = resp.Body.Close()
		if err != nil {
			klog.Errorf("failed to close response's body with err:%v", err)
		}

		if statusCode != http.StatusOK {
			klog.Warningf("internal error and status code: %d", resp.StatusCode)
		} else {
			kubeletReadyChan <- struct{}{}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}
