/*
Copyright 2023 The KubeEdge Authors.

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

package taskexecutor

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/shirou/gopsutil/cpu"
	"github.com/shirou/gopsutil/disk"
	"github.com/shirou/gopsutil/v3/mem"

	api "github.com/kubeedge/api/apis/fsm/v1alpha1"
	"github.com/kubeedge/kubeedge/common/types"
	"github.com/kubeedge/kubeedge/pkg/util/fsm"
)

const (
	MaxCPUUsage  float64 = 80
	MaxMemUsage  float64 = 80
	MaxDiskUsage float64 = 80
)

func preCheck(taskReq types.NodeTaskRequest) fsm.Event {
	event := fsm.Event{
		Type:   "Check",
		Action: api.ActionSuccess,
		Msg:    "",
	}

	data, err := json.Marshal(taskReq.Item)
	if err != nil {
		event.Action = api.ActionFailure
		event.Msg = err.Error()
		return event
	}
	var checkItems types.NodePreCheckRequest
	err = json.Unmarshal(data, &checkItems)
	if err != nil {
		event.Action = api.ActionFailure
		event.Msg = err.Error()
		return event
	}

	var failed bool
	var checkResult = map[string]string{}
	var checkFunc = map[string]func() error{
		"cpu":  checkCPU,
		"mem":  checkMem,
		"disk": checkDisk,
	}
	for _, item := range checkItems.CheckItem {
		f, ok := checkFunc[item]
		if !ok {
			checkResult[item] = "check item not support"
			continue
		}
		err = f()
		if err != nil {
			failed = true
			checkResult[item] = err.Error()
			continue
		}
		checkResult[item] = "ok"
	}
	if !failed {
		return event
	}
	event.Action = api.ActionFailure
	result, err := json.Marshal(checkResult)
	if err != nil {
		event.Msg = err.Error()
		return event
	}
	event.Msg = string(result)
	return event
}

func checkCPU() error {
	cpuUsage, err := cpu.Percent(100*time.Millisecond, false)
	if err != nil {
		return err
	}
	var usage float64
	for _, percpu := range cpuUsage {
		usage += percpu / float64(len(cpuUsage))
	}
	if usage > MaxCPUUsage {
		return fmt.Errorf("current cpu usage is %f, which exceeds the maximum allowed usage %f", usage, MaxCPUUsage)
	}
	return nil
}

func checkMem() error {
	memInfo, err := mem.VirtualMemory()
	if err != nil {
		return err
	}
	memUsedPercent := memInfo.UsedPercent
	if memUsedPercent > MaxMemUsage {
		return fmt.Errorf("current mem usage is %f, which exceeds the maximum allowed usage %f", memUsedPercent, MaxMemUsage)
	}
	return nil
}

// diskUsage is disk.Usage; tests replace it.
var diskUsage = disk.Usage

// checkDisk checks the usage of the root filesystem, as the v1alpha2 pre-check does.
// Checking every mount point (disk.Partitions(true)) included read-only images such as
// snap squashfs mounts, which always report 100% usage, and mount points that cannot be
// read, so the check failed on nodes with plenty of free disk space.
func checkDisk() error {
	usage, err := diskUsage("/")
	if err != nil {
		return fmt.Errorf("failed to get disk usage, err: %v", err)
	}
	if usage.UsedPercent > MaxDiskUsage {
		return fmt.Errorf("current disk usage is %f, which exceeds the maximum allowed usage %f",
			usage.UsedPercent, MaxDiskUsage)
	}
	return nil
}

func normalInit(types.NodeTaskRequest) fsm.Event {
	return fsm.Event{
		Type:   "Init",
		Action: api.ActionSuccess,
		Msg:    "",
	}
}
