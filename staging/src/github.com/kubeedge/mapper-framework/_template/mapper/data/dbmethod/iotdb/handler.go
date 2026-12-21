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

package iotdb

import (
	"context"
	"strings"
	"time"

	"k8s.io/klog/v2"

	"github.com/kubeedge/Template/driver"
	"github.com/kubeedge/mapper-framework/pkg/common"
)

// DataHandler polls the device property and writes samples to IoTDB.
func DataHandler(ctx context.Context, twin *common.Twin, driverClient *driver.CustomizedClient, visitorConfig *driver.VisitorConfig, dataModel *common.DataModel) {
	if twin == nil || twin.Property == nil || dataModel == nil {
		klog.Error("iotdb data handler received incomplete device data")
		return
	}
	dbConfig, err := NewDataBaseClient(twin.Property.PushMethod.DBMethod.DBConfig.IoTDBClientConfig)
	if err != nil {
		klog.Errorf("new iotdb database client error: %v", err)
		return
	}
	dataType := strings.TrimSpace(twin.Property.PProperty.DataType)
	if dataType == "" {
		dataType = strings.TrimSpace(dataModel.Type)
	}
	initialized := false
	initFailures := 0
	var nextInit time.Time
	// tryInit initializes the IoTDB writer. It returns false when the
	// configuration can never work and the handler should stop.
	tryInit := func() bool {
		if initialized || time.Now().Before(nextInit) {
			return true
		}
		err := dbConfig.InitDbClient(dataModel, dataType)
		if err == nil {
			initialized = true
			initFailures = 0
			return true
		}
		if !isRetryable(err) {
			klog.Errorf("init iotdb database client error: %v", err)
			return false
		}
		initFailures++
		nextInit = time.Now().Add(reconnectDelay(initFailures))
		klog.Errorf("init iotdb database client error, will retry: %v", err)
		return true
	}
	if !tryInit() {
		return
	}

	reportCycle := time.Millisecond * time.Duration(twin.Property.ReportCycle)
	if reportCycle <= 0 {
		reportCycle = common.DefaultReportCycle
	}
	ticker := time.NewTicker(reportCycle)
	go func() {
		defer ticker.Stop()
		defer func() {
			if err := dbConfig.CloseSession(); err != nil {
				klog.Errorf("close iotdb session failed: %v", err)
			}
		}()
		for {
			select {
			case <-ticker.C:
				if !tryInit() {
					return
				}
				if !initialized {
					continue
				}
				deviceData, err := driverClient.GetDeviceData(visitorConfig)
				if err != nil {
					klog.Errorf("iotdb publish error: %v", err)
					continue
				}
				sData, err := common.ConvertToString(deviceData)
				if err != nil {
					klog.Errorf("failed to convert iotdb publish data: %v", err)
					continue
				}
				dataModel.SetValue(sData)
				dataModel.SetTimeStamp()
				if err := dbConfig.AddData(dataModel); err != nil {
					klog.Errorf("iotdb database add data error: %v", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}
