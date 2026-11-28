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
	"math"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	dmiapi "github.com/kubeedge/api/apis/dmi/v1beta1"
	"github.com/kubeedge/mapper-framework/pkg/common"
)

func TestBuildProtocolFromGrpcFloatingPointConfig(t *testing.T) {
	const key = "sample"
	tests := []struct {
		name    string
		wrapper proto.Message
		decoded interface{}
		want    float64
	}{
		{"double precision", wrapperspb.Double(16777217), float64(16777217), 16777217},
		{"maximum float64", wrapperspb.Double(math.MaxFloat64), float64(math.MaxFloat64), math.MaxFloat64},
		{"smallest nonzero float64", wrapperspb.Double(math.SmallestNonzeroFloat64), float64(math.SmallestNonzeroFloat64), math.SmallestNonzeroFloat64},
		{"legacy float32", wrapperspb.Float(1.25), float32(1.25), 1.25},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value, err := anypb.New(tt.wrapper)
			if err != nil {
				t.Fatal(err)
			}
			device := &dmiapi.Device{Spec: &dmiapi.DeviceSpec{
				Protocol: &dmiapi.ProtocolConfig{
					ProtocolName: "example",
					ConfigData:   &dmiapi.CustomizedValue{Data: map[string]*anypb.Any{key: value}},
				},
			}}
			got, err := BuildProtocolFromGrpc(device)
			if err != nil {
				t.Fatal(err)
			}
			var config struct {
				ConfigData map[string]float64 `json:"configData"`
			}
			if err := json.Unmarshal(got.ConfigData, &config); err != nil {
				t.Fatal(err)
			}
			if sample, ok := config.ConfigData[key]; !ok || sample != tt.want {
				t.Errorf("mapper config = %s, want %s = %g", got.ConfigData, key, tt.want)
			}
			if decoded, err := common.DecodeAnyValue(value); err != nil || decoded != tt.decoded {
				t.Errorf("DecodeAnyValue() = %v (%T), %v; want %v (%T)", decoded, decoded, err, tt.decoded, tt.decoded)
			}
		})
	}
}
