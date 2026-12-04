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

package messagehandler

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	cloudmodules "github.com/kubeedge/kubeedge/cloud/pkg/common/modules"
	"github.com/kubeedge/kubeedge/edge/mocks/edgehub"
	"github.com/kubeedge/kubeedge/edge/pkg/common/message"
	"github.com/kubeedge/kubeedge/edge/pkg/common/modules"
	"github.com/kubeedge/kubeedge/edge/pkg/edgehub/clients"
)

const (
	// syncCaller stands in for an edge module waiting on SendToGroupSync.
	syncCaller     = "messagehandler-test-sync-caller"
	receiveTimeout = 5 * time.Second
)

// moduleGroups are the modules the handlers forward to, in the groups edgecore
// registers them in.
var moduleGroups = map[string]string{
	modules.MetaManagerModuleName: modules.MetaGroup,
	modules.DeviceTwinModuleName:  modules.TwinGroup,
	modules.EventBusModuleName:    modules.BusGroup,
	modules.ServiceBusModuleName:  modules.BusGroup,
	modules.TaskManagerModuleName: modules.TaskManagerGroup,
}

// The handlers call the beehive context directly, so the tests use the real
// channel context.
func init() {
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	addModule := func(module, group string) {
		beehiveContext.AddModule(&common.ModuleInfo{ModuleName: module, ModuleType: common.MsgCtxTypeChannel})
		beehiveContext.AddModuleGroup(module, group)
	}
	for module, group := range moduleGroups {
		addModule(module, group)
	}
	addModule(syncCaller, syncCaller)
	RegisterHandlers()
}

// receiveFrom returns the next message for the module, or fails the test.
// beehiveContext.Receive blocks forever on an empty channel, so it runs in a
// goroutine.
func receiveFrom(t *testing.T, module string) model.Message {
	t.Helper()
	received := make(chan model.Message, 1)
	go func() {
		if msg, err := beehiveContext.Receive(module); err == nil {
			received <- msg
		}
	}()
	select {
	case msg := <-received:
		return msg
	case <-time.After(receiveTimeout):
		t.Fatalf("no message reached module %q within %v", module, receiveTimeout)
		return model.Message{}
	}
}

// assertNothingForwarded sends a sentinel to every module in moduleGroups and
// expects to receive it first, so no handler left a message in front of it.
func assertNothingForwarded(t *testing.T) {
	t.Helper()
	for module := range moduleGroups {
		sentinel := model.NewMessage("").BuildRouter("test", "sentinel", "", "")
		beehiveContext.Send(module, *sentinel)
		got := receiveFrom(t, module)
		assert.Equal(t, sentinel.GetID(), got.GetID(), "module %q got an unexpected message", module)
	}
}

func newMessage(parentID, source, group string) *model.Message {
	return model.NewMessage(parentID).
		BuildRouter(source, group, "default/pod/test", model.UpdateOperation).
		FillBody("content")
}

func TestHandlerFilters(t *testing.T) {
	groups := []string{
		message.ResourceGroupName, message.FuncGroupName, message.UserGroupName,
		modules.TwinGroup, cloudmodules.TaskManagerModuleName,
		modules.BusGroup, modules.EdgedGroup, "Resource", "",
	}
	tests := []struct {
		name       string
		newHandler func() *SimpleHandler
		accepts    []string
	}{
		{name: "meta", newHandler: newMetaMessageHandler, accepts: []string{message.ResourceGroupName, message.FuncGroupName}},
		{name: "twin", newHandler: newTwinMessageHandler, accepts: []string{modules.TwinGroup}},
		{name: "bus", newHandler: newBusMessageHandler, accepts: []string{message.UserGroupName}},
		{name: "task", newHandler: newTaskMessageHandler, accepts: []string{cloudmodules.TaskManagerModuleName}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := tt.newHandler()
			for _, group := range groups {
				want := slices.Contains(tt.accepts, group)
				assert.Equal(t, want, h.Filter(newMessage("", "test", group)), "group %q", group)
			}
		})
	}
}

func TestProcessHandlerRouting(t *testing.T) {
	tests := []struct {
		name       string
		msg        *model.Message
		wantModule string
		wantErr    string
	}{
		{
			name:       "resource group to metamanager",
			msg:        newMessage("", "edgecontroller", message.ResourceGroupName),
			wantModule: modules.MetaManagerModuleName,
		},
		{
			name:       "func group to metamanager",
			msg:        newMessage("", "edgecontroller", message.FuncGroupName),
			wantModule: modules.MetaManagerModuleName,
		},
		{
			name:       "twin group to devicetwin",
			msg:        newMessage("", "devicecontroller", modules.TwinGroup),
			wantModule: modules.DeviceTwinModuleName,
		},
		{
			// The twin handler has no response branch.
			name:       "twin group with parent ID still to devicetwin",
			msg:        newMessage("parent", "devicecontroller", modules.TwinGroup),
			wantModule: modules.DeviceTwinModuleName,
		},
		{
			name:       "user group from router_eventbus to eventbus",
			msg:        newMessage("", "router_eventbus", message.UserGroupName),
			wantModule: modules.EventBusModuleName,
		},
		{
			name:       "user group from router_servicebus to servicebus",
			msg:        newMessage("", "router_servicebus", message.UserGroupName),
			wantModule: modules.ServiceBusModuleName,
		},
		{
			name:       "taskmanager group to taskmanager",
			msg:        newMessage("", cloudmodules.TaskManagerModuleName, cloudmodules.TaskManagerModuleName),
			wantModule: modules.TaskManagerModuleName,
		},
		{
			name:    "unknown group has no handler",
			msg:     newMessage("", "edgecontroller", modules.EdgedGroup),
			wantErr: "failed to handle message, no handler found for the message, message group: edged",
		},
		{
			name:    "empty message has no handler",
			msg:     &model.Message{},
			wantErr: "failed to handle message, no handler found for the message, message group: ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No expectations: the test fails if a handler uses the cloud client.
			client := edgehub.NewMockAdapter(gomock.NewController(t))
			err := ProcessHandler(*tt.msg, client)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, *tt.msg, receiveFrom(t, tt.wantModule))
		})
	}
}

// TestProcessHandlerDeliversResponse checks that a cloud response (ParentID
// set) goes back to the module waiting for it, not to the forwarding target.
func TestProcessHandlerDeliversResponse(t *testing.T) {
	tests := []struct {
		name   string
		source string
		group  string
	}{
		{name: "meta resource group", source: "edgecontroller", group: message.ResourceGroupName},
		{name: "meta func group", source: "edgecontroller", group: message.FuncGroupName},
		// The bus handler checks ParentID before it switches on the source.
		{name: "bus from router_eventbus", source: "router_eventbus", group: message.UserGroupName},
		{name: "bus from router_servicebus", source: "router_servicebus", group: message.UserGroupName},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// SendToGroupSync registers a buffered response channel for the
			// request ID and returns nil only if a response with that ParentID
			// arrives. Receiving the request proves the channel exists.
			request := newMessage("", syncCaller, syncCaller)
			syncErr := make(chan error, 1)
			go func() { syncErr <- beehiveContext.SendToGroupSync(syncCaller, *request, receiveTimeout) }()
			receiveFrom(t, syncCaller)

			require.NoError(t, ProcessHandler(*newMessage(request.GetID(), tt.source, tt.group), nil))
			select {
			case err := <-syncErr:
				assert.NoError(t, err, "the waiting caller did not get the response")
			case <-time.After(2 * receiveTimeout):
				t.Fatal("SendToGroupSync did not return")
			}
			assertNothingForwarded(t)
		})
	}
}

// TestProcessHandlerDropsMessage checks that messages a handler accepts but
// cannot deliver are dropped without an error.
func TestProcessHandlerDropsMessage(t *testing.T) {
	tests := []struct {
		name string
		msg  *model.Message
	}{
		{name: "bus message from unknown source", msg: newMessage("", "router_rulebus", message.UserGroupName)},
		{name: "bus message with empty source", msg: newMessage("", "", message.UserGroupName)},
		{name: "bus message from module name, not router", msg: newMessage("", modules.EventBusModuleName, message.UserGroupName)},
		{name: "meta response with no waiting caller", msg: newMessage("no-such-request", "edgecontroller", message.ResourceGroupName)},
		{name: "bus response with no waiting caller", msg: newMessage("no-such-request", "router_servicebus", message.UserGroupName)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.NoError(t, ProcessHandler(*tt.msg, nil))
			assertNothingForwarded(t)
		})
	}
}

func TestSimpleHandler(t *testing.T) {
	tests := []struct {
		name       string
		filter     bool
		processErr error
	}{
		{name: "filter true and process succeeds", filter: true},
		{name: "filter false", filter: false},
		{name: "process error is returned unchanged", filter: true, processErr: errors.New("process failed")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := newMessage("", "test", "test")
			client := edgehub.NewMockAdapter(gomock.NewController(t))
			var filtered, processed *model.Message
			var gotClient clients.Adapter
			h := &SimpleHandler{
				FilterFunc: func(m *model.Message) bool {
					filtered = m
					return tt.filter
				},
				ProcessFunc: func(m *model.Message, c clients.Adapter) error {
					processed, gotClient = m, c
					return tt.processErr
				},
			}

			assert.Equal(t, tt.filter, h.Filter(msg))
			assert.Same(t, msg, filtered)
			assert.Equal(t, tt.processErr, h.Process(msg, client))
			assert.Same(t, msg, processed)
			assert.Equal(t, client, gotClient)
		})
	}
}

// TestProcessHandlerSelection replaces the registered handlers with recording
// ones to check how ProcessHandler picks a handler and reports errors.
func TestProcessHandlerSelection(t *testing.T) {
	saved := handlers
	t.Cleanup(func() { handlers = saved })

	type recorder struct {
		handler   *SimpleHandler
		processed bool
	}
	newRecorder := func(match bool, processErr error) *recorder {
		r := &recorder{}
		r.handler = &SimpleHandler{
			FilterFunc: func(*model.Message) bool { return match },
			ProcessFunc: func(*model.Message, clients.Adapter) error {
				r.processed = true
				return processErr
			},
		}
		return r
	}
	const noHandlerErr = "failed to handle message, no handler found for the message, message group: test-group"

	tests := []struct {
		name          string
		recorders     []*recorder
		wantProcessed []bool
		wantErr       string
	}{
		{
			name:          "first matching handler wins",
			recorders:     []*recorder{newRecorder(true, nil), newRecorder(true, nil)},
			wantProcessed: []bool{true, false},
		},
		{
			name:          "non-matching handler is skipped",
			recorders:     []*recorder{newRecorder(false, nil), newRecorder(true, nil)},
			wantProcessed: []bool{false, true},
		},
		{
			name:          "process error is wrapped and stops the search",
			recorders:     []*recorder{newRecorder(true, errors.New("boom")), newRecorder(true, nil)},
			wantProcessed: []bool{true, false},
			wantErr:       "failed to handle message, message group: test-group, error: boom",
		},
		{
			name:          "no handler matches",
			recorders:     []*recorder{newRecorder(false, nil), newRecorder(false, nil)},
			wantProcessed: []bool{false, false},
			wantErr:       noHandlerErr,
		},
		{
			name:    "no handlers registered",
			wantErr: noHandlerErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handlers = nil
			for _, r := range tt.recorders {
				handlers = append(handlers, r.handler)
			}

			err := ProcessHandler(*newMessage("", "test", "test-group"), nil)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
			for i, r := range tt.recorders {
				assert.Equal(t, tt.wantProcessed[i], r.processed, "handler %d", i)
			}
		})
	}
}
