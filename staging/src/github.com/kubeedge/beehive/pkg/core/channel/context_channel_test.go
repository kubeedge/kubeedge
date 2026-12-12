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

package channel

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kubeedge/beehive/pkg/common"
	"github.com/kubeedge/beehive/pkg/core/model"
)

func newTestContext() *Context {
	return &Context{
		channels:     make(map[string]chan model.Message),
		typeChannels: make(map[string]map[string]chan model.Message),
		anonChannels: make(map[string]chan model.Message),
	}
}

func addTestModule(ctx *Context, module, group string) {
	ctx.AddModule(&common.ModuleInfo{ModuleName: module, ModuleType: common.MsgCtxTypeChannel})
	ctx.AddModuleGroup(module, group)
}

func TestGetTypeChannelReturnsCopy(t *testing.T) {
	ctx := newTestContext()
	addTestModule(ctx, "module-a", "group")

	modules := ctx.getTypeChannel("group")
	if len(modules) != 1 {
		t.Fatalf("expected 1 module in group, got %d", len(modules))
	}

	addTestModule(ctx, "module-b", "group")
	ctx.delChannel("module-a")

	if _, ok := modules["module-a"]; !ok || len(modules) != 1 {
		t.Fatalf("map returned by getTypeChannel changed after the group was modified: %v", modules)
	}
	if modules := ctx.getTypeChannel("group"); len(modules) != 1 || modules["module-b"] == nil {
		t.Fatalf("expected only module-b in group, got %v", modules)
	}
}

func TestGetTypeChannelUnknownGroup(t *testing.T) {
	ctx := newTestContext()
	if modules := ctx.getTypeChannel("missing"); modules != nil {
		t.Fatalf("expected nil for an unknown group, got %v", modules)
	}
}

// TestSendToGroupWhileGroupChanges sends to a group while modules join and
// leave it, as happens when beehive starts modules one by one or cleans them
// up on shutdown. Run with -race to catch unsynchronized access to the group.
func TestSendToGroupWhileGroupChanges(t *testing.T) {
	ctx := newTestContext()
	const group = "group"
	addTestModule(ctx, "sender", group)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	// Keep the sender's channel from filling up.
	go func() {
		defer wg.Done()
		ch := ctx.getChannel("sender")
		for {
			select {
			case <-stop:
				return
			case <-ch:
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			module := fmt.Sprintf("module-%d", i)
			addTestModule(ctx, module, group)
			ctx.delChannel(module)
		}
	}()

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		ctx.SendToGroup(group, *model.NewMessage(""))
		if err := ctx.SendToGroupSync(group, *model.NewMessage(""), time.Millisecond); err == nil {
			t.Fatal("expected SendToGroupSync to time out because no module responds")
		}
	}
	close(stop)
	wg.Wait()
}

func TestSendToGroupSyncReportsSendTimeouts(t *testing.T) {
	ctx := newTestContext()
	addTestModule(ctx, "module", "group")
	// Fill the module channel so the message cannot be delivered.
	ch := ctx.getChannel("module")
	for i := 0; i < cap(ch); i++ {
		ch <- *model.NewMessage("")
	}

	err := ctx.SendToGroupSync("group", *model.NewMessage(""), 50*time.Millisecond)
	if err == nil {
		t.Fatal("expected SendToGroupSync to fail")
	}
}
