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

package upstream

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operationsv1alpha2 "github.com/kubeedge/api/apis/operations/v1alpha2"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/controllermanager/nodetask"
	"github.com/kubeedge/kubeedge/cloud/pkg/taskmanager/status"
	taskmsg "github.com/kubeedge/kubeedge/pkg/nodetask/message"
)

// The edge node reports Check and BackUp without a finish time, as EdgeCore v1.23
// and earlier do, and then never reports Update. The node task must still time out.
func TestConfigUpdateJobNodeTimesOutWithoutEdgeFinishTime(t *testing.T) {
	const (
		jobName  = "test-job"
		nodeName = "node1"
	)
	ctx := context.TODO()
	res := taskmsg.Resource{
		APIVersion:   "operations.kubeedge.io/v1alpha2",
		ResourceType: operationsv1alpha2.ResourceConfigUpdateJob,
		JobName:      jobName,
		NodeName:     nodeName,
	}

	var actionFlow []operationsv1alpha2.ConfigUpdateJobActionStatus
	patches := gomonkey.NewPatches()
	defer patches.Reset()
	patches.ApplyFunc(status.GetConfigeUpdateJobStatusUpdater, func() *status.StatusUpdater {
		return &status.StatusUpdater{}
	})
	patches.ApplyMethodFunc(reflect.TypeOf(&status.StatusUpdater{}), "UpdateStatus",
		func(opts status.UpdateStatusOptions) {
			act, ok := opts.ActionStatus.(*operationsv1alpha2.ConfigUpdateJobActionStatus)
			require.True(t, ok)
			actionFlow = append(actionFlow, *act)
			opts.Callback(nil)
		})

	handler := &ConfigUpdateJobHandler{
		logger: klog.Background(),
	}
	for _, action := range []operationsv1alpha2.ConfigUpdateJobAction{
		operationsv1alpha2.ConfigUpdateJobActionCheck,
		operationsv1alpha2.ConfigUpdateJobActionBackUp,
	} {
		msg := model.NewMessage("").
			SetResourceOperation(res.String(), taskmsg.OperationUpdateNodeActionStatus).
			FillBody(taskmsg.UpstreamMessage{Action: string(action), Succ: true})
		upmsg, msgres, err := parseUpstreamMessage(*msg)
		require.NoError(t, err)
		require.NoError(t, handleUpstreamMessage(handler, upmsg, msgres))
	}
	require.Len(t, actionFlow, 2)

	timeoutSeconds := uint32(1)
	scheme := runtime.NewScheme()
	scheme.AddKnownTypes(operationsv1alpha2.SchemeGroupVersion,
		&operationsv1alpha2.ConfigUpdateJob{},
		&operationsv1alpha2.ConfigUpdateJobList{},
	)
	cli := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(&operationsv1alpha2.ConfigUpdateJob{
			ObjectMeta: metav1.ObjectMeta{Name: jobName},
			Spec: operationsv1alpha2.ConfigUpdateJobSpec{
				NodeNames:      []string{nodeName},
				TimeoutSeconds: &timeoutSeconds,
			},
			Status: operationsv1alpha2.ConfigUpdateJobStatus{
				Phase: operationsv1alpha2.JobPhaseInProgress,
				NodeStatus: []operationsv1alpha2.ConfigUpdateJobNodeTaskStatus{{
					NodeName:   nodeName,
					Phase:      operationsv1alpha2.NodeTaskPhaseInProgress,
					ActionFlow: actionFlow,
				}},
			},
		}).
		WithStatusSubresource(&operationsv1alpha2.ConfigUpdateJob{}).
		Build()

	// Action times have second precision, so wait a little longer than timeoutSeconds.
	time.Sleep(time.Duration(timeoutSeconds)*time.Second + 100*time.Millisecond)

	cmHandler := nodetask.NewConfigUpdateJobReconcileHandler(cli, nil)
	require.NoError(t, cmHandler.CheckTimeout(ctx, jobName))

	var job operationsv1alpha2.ConfigUpdateJob
	require.NoError(t, cli.Get(ctx, client.ObjectKey{Name: jobName}, &job))
	assert.Equal(t, operationsv1alpha2.NodeTaskPhaseUnknown, job.Status.NodeStatus[0].Phase)
	assert.Equal(t, nodetask.NodeTaskReasonTimeout, job.Status.NodeStatus[0].Reason)
}
