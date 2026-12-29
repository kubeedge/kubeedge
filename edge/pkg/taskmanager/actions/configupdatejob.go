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
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"unicode"

	"github.com/go-logr/logr"
	klog "k8s.io/klog/v2"

	operationsv1alpha2 "github.com/kubeedge/api/apis/operations/v1alpha2"
	"github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/dbclient"
	"github.com/kubeedge/kubeedge/pkg/nodetask/actionflow"
	taskmsg "github.com/kubeedge/kubeedge/pkg/nodetask/message"
	"github.com/kubeedge/kubeedge/pkg/util/execs"
	"github.com/kubeedge/kubeedge/pkg/util/keadmset"
)

func newConfigUpdateJobRunner() *ActionRunner {
	logger := klog.Background().WithName("config-update-job-runner")
	handler := configUpdateJobActionHandler{
		logger: logger,
	}
	runner := &ActionRunner{
		Flow:               actionflow.FlowConfigUpdateJob,
		ReportActionStatus: handler.reportActionStatus,
		GetSpecSerializer:  handler.getSpecSerializer,
		Logger:             logger,
	}
	runner.addAction(string(operationsv1alpha2.ConfigUpdateJobActionCheck), handler.checkItems)
	runner.addAction(string(operationsv1alpha2.ConfigUpdateJobActionBackUp), handler.backup)
	runner.addAction(string(operationsv1alpha2.ConfigUpdateJobActionUpdate), handler.updateConfig)
	runner.addAction(string(operationsv1alpha2.ConfigUpdateJobActionRollBack), handler.rollback)
	return runner
}

type configUpdateJobActionResponse struct {
	baseActionResponse
}

// Check that configUpdateJobActionResponse implements ActionResponse interface.
var _ ActionResponse = (*configUpdateJobActionResponse)(nil)

// configUpdateJobActionHandler defines action-related functions
type configUpdateJobActionHandler struct {
	logger logr.Logger
}

func (h *configUpdateJobActionHandler) checkItems(
	_ctx context.Context,
	_jobname, _nodename string,
	specser SpecSerializer,
) ActionResponse {
	resp := new(configUpdateJobActionResponse)
	spec, ok := specser.GetSpec().(*operationsv1alpha2.ConfigUpdateJobSpec)
	if !ok {
		resp.err = fmt.Errorf("failed to conv spec to ConfigUpdateJobSpec, actual type %T", specser.GetSpec())
		return resp
	}
	if len(spec.UpdateFields) == 0 {
		resp.err = errors.New("no fields to update")
		return resp
	}
	resp.err = checkUpdateFields(spec.UpdateFields)
	return resp
}

// checkUpdateFields refuses the fields that keadm --set would not split as they are written,
// and so skip or change without an error. Its errors leave out the values: they can be passwords.
func checkUpdateFields(fields map[string]string) error {
	var hasEqual bool
	for key, value := range fields {
		if strings.ContainsAny(key, `=,"{}`) {
			return errors.New("a field name has an equals sign, comma, double quote or brace")
		}
		unclosed, err := scanSetValue(value)
		equal := strings.Contains(value, "=")
		switch {
		case err != nil:
			return fmt.Errorf("the value of %s has %w", key, err)
		case keadmset.MayHideField(value):
			return fmt.Errorf("the value of %s has a comma and an equals sign after a double quote or brace inside it", key)
		case unclosed && len(fields) > 1:
			return fmt.Errorf("the value of %s has an unclosed double quote or brace: "+
				"close it, or update this field in a job of its own", key)
		}
		hasEqual = hasEqual || equal
	}
	if hasEqual {
		return checkKeadmTakesEqualsSign()
	}
	return nil
}

// checkKeadmTakesEqualsSign returns an error if keadm is one that skips a value with an
// equals sign and still succeeds. It can be older or newer than this edgecore.
func checkKeadmTakesEqualsSign() error {
	out, err := exec.Command("keadm", "config-update", "--help").Output()
	if err != nil {
		return fmt.Errorf("failed to get the help of keadm config-update, err: %w", err)
	}
	if !strings.Contains(string(out), keadmset.EqualsSignHelp) {
		return errors.New("a value has an equals sign, which needs a newer keadm on the node")
	}
	return nil
}

// scanSetValue follows parseSetByComma of keadm. It returns an error for a comma, where
// keadm would split the value, and for a space, which keadm would drop; spaces around the
// value do not count. If the value is unclosed, keadm would take in the field after it.
func scanSetValue(value string) (unclosed bool, err error) {
	var inQuotes, inBraces bool
	for _, char := range strings.TrimSpace(value) {
		switch {
		case char == '"':
			inQuotes = !inQuotes
		case inQuotes:
		case char == '{':
			inBraces = true
		case char == '}':
			inBraces = false
		case inBraces:
		case char == ',':
			return false, errors.New("a comma outside double quotes and braces")
		case unicode.IsSpace(char):
			return false, errors.New("a space outside double quotes and braces")
		}
	}
	return inQuotes || inBraces, nil
}

func (h *configUpdateJobActionHandler) backup(
	_ctx context.Context,
	_jobname, _nodename string,
	_specser SpecSerializer,
) ActionResponse {
	resp := new(configUpdateJobActionResponse)
	cmdStr := execs.NewCommand("keadm backup edge")
	err := cmdStr.Exec()
	if err != nil {
		resp.err = err
		return resp
	}
	return resp
}

func (h *configUpdateJobActionHandler) updateConfig(
	_ctx context.Context,
	jobname, nodename string,
	specser SpecSerializer,
) ActionResponse {
	resp := new(configUpdateJobActionResponse)
	spec, ok := specser.GetSpec().(*operationsv1alpha2.ConfigUpdateJobSpec)
	if !ok {
		resp.err = fmt.Errorf("failed to conv spec to ConfigUpdateJobSpec, actual type %T", specser.GetSpec())
		return resp
	}

	// keadm config-update restarts EdgeCore, which stops this process before the result
	// of the action is reported. Save a record so that the result can be reported from
	// the config-update report after EdgeCore is restarted(hub_connected_hooker.go).
	configUpdateDao := dbclient.NewConfigUpdate()
	if err := configUpdateDao.Save(jobname, nodename, spec); err != nil {
		resp.err = fmt.Errorf("failed to save config update record, err: %w", err)
		return resp
	}

	args := buildConfigUpdateArgs(spec.UpdateFields)
	cmd := exec.Command("keadm", args...)
	out, err := cmd.CombinedOutput()
	// EdgeCore was not restarted, the result is reported by the action runner.
	if delErr := configUpdateDao.Delete(); delErr != nil {
		h.logger.Error(delErr, "failed to delete config update record")
	}
	if err != nil {
		resp.err = fmt.Errorf("update config failed, err: %w, output: %s", err, out)
		return resp
	}
	return resp
}

func (h *configUpdateJobActionHandler) rollback(
	_ctx context.Context,
	_jobname, _nodename string,
	specser SpecSerializer,
) ActionResponse {
	resp := new(configUpdateJobActionResponse)
	cmdStr := execs.NewCommand("keadm rollback edge")
	resp.err = cmdStr.Exec()
	return resp
}

func (h *configUpdateJobActionHandler) getSpecSerializer(specData []byte) (SpecSerializer, error) {
	return NewSpecSerializer(specData, func(d []byte) (any, error) {
		var spec operationsv1alpha2.ConfigUpdateJobSpec
		if err := json.Unmarshal(d, &spec); err != nil {
			return nil, err
		}
		return &spec, nil
	})
}

func (h *configUpdateJobActionHandler) reportActionStatus(jobname, nodename, action string, resp ActionResponse) {
	res := taskmsg.Resource{
		APIVersion:   operationsv1alpha2.SchemeGroupVersion.String(),
		ResourceType: operationsv1alpha2.ResourceConfigUpdateJob,
		JobName:      jobname,
		NodeName:     nodename,
	}
	body := taskmsg.UpstreamMessage{
		Action: action,
	}
	if err := resp.Error(); err != nil {
		body.Succ = false
		body.Reason = err.Error()
	} else {
		body.Succ = true
	}
	message.ReportNodeTaskStatus(res, body)
}

func buildConfigUpdateArgs(updateFields map[string]string) []string {
	setFields := make([]string, 0, len(updateFields))
	for updateKey, updateVal := range updateFields {
		setFields = append(setFields, fmt.Sprintf("%s=%s", updateKey, updateVal))
	}
	sort.Strings(setFields)

	return []string{"config-update", "--set", strings.Join(setFields, ",")}
}
