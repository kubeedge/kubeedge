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

package parse

import (
	"encoding/json"
	"testing"

	dmiapi "github.com/kubeedge/api/apis/dmi/v1beta1"
	"github.com/kubeedge/mapper-framework/pkg/common"
)

func TestGetDeviceFromGrpcIoTDBPushMethod(t *testing.T) {
	device := &dmiapi.Device{
		Name:      "temperature-sensor",
		Namespace: "default",
		Spec: &dmiapi.DeviceSpec{
			DeviceModelReference: "sensor-model",
			Protocol: &dmiapi.ProtocolConfig{
				ProtocolName: "modbus",
			},
			Properties: []*dmiapi.DeviceProperty{
				{
					Name: "temperature",
					Desired: &dmiapi.TwinProperty{
						Value:    "",
						Metadata: map[string]string{},
					},
					Visitors: &dmiapi.VisitorConfig{
						ProtocolName: "modbus",
						ConfigData:   &dmiapi.CustomizedValue{},
					},
					PushMethod: &dmiapi.PushMethod{
						DbMethod: &dmiapi.DBMethod{
							Iotdb: &dmiapi.DBMethodIoTDB{
								IotdbClientConfig: &dmiapi.IoTDBClientConfig{
									Addr:     "127.0.0.1:6667",
									Database: "kubeedge",
									UserName: "root",
									Model:    "tree",
								},
							},
						},
					},
				},
			},
		},
	}
	model := &common.DeviceModel{
		Name:      "sensor-model",
		Namespace: "default",
		Properties: []common.ModelProperty{
			{Name: "temperature", DataType: "float"},
		},
	}

	instance, err := GetDeviceFromGrpc(device, model)
	if err != nil {
		t.Fatalf("GetDeviceFromGrpc() error = %v", err)
	}
	if len(instance.Properties) != 1 {
		t.Fatalf("GetDeviceFromGrpc() properties = %d, want 1", len(instance.Properties))
	}
	property := instance.Properties[0]
	if property.PushMethod.DBMethod.DBMethodName != "iotdb" {
		t.Fatalf("DBMethodName = %q, want iotdb", property.PushMethod.DBMethod.DBMethodName)
	}
	var cfg struct {
		Addr     string `json:"addr"`
		Database string `json:"database"`
		UserName string `json:"userName"`
		Model    string `json:"model"`
	}
	if err := json.Unmarshal(property.PushMethod.DBMethod.DBConfig.IoTDBClientConfig, &cfg); err != nil {
		t.Fatalf("unmarshal IoTDB client config: %v", err)
	}
	if cfg.Addr != "127.0.0.1:6667" || cfg.Database != "kubeedge" || cfg.UserName != "root" || cfg.Model != "tree" {
		t.Fatalf("unexpected IoTDB client config: %+v", cfg)
	}
	if len(instance.Twins) != 1 || instance.Twins[0].Property == nil {
		t.Fatalf("GetDeviceFromGrpc() twins = %+v, want twin with property", instance.Twins)
	}
	if instance.Twins[0].Property.PushMethod.DBMethod.DBMethodName != "iotdb" {
		t.Fatalf("twin DBMethodName = %q, want iotdb", instance.Twins[0].Property.PushMethod.DBMethod.DBMethodName)
	}
}
