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

package dmiserver

import (
	"encoding/json"
	"testing"

	pb "github.com/kubeedge/api/apis/dmi/v1beta1"
	"github.com/kubeedge/kubeedge/cloud/pkg/devicecontroller/types"
)

const testProperty = "temperature"

func TestCreateMessageTwinUpdate(t *testing.T) {
	tests := []struct {
		name         string
		twin         *pb.Twin
		wantExpected *string
		wantActual   *string
	}{
		{
			name: "reported and observed desired values",
			twin: &pb.Twin{
				PropertyName:    testProperty,
				ObservedDesired: &pb.TwinProperty{Value: "20"},
				Reported:        &pb.TwinProperty{Value: "21"},
			},
			wantExpected: strPtr("20"),
			wantActual:   strPtr("21"),
		},
		{
			name: "reported value only",
			twin: &pb.Twin{
				PropertyName: testProperty,
				Reported:     &pb.TwinProperty{Value: "21"},
			},
			wantActual: strPtr("21"),
		},
		{
			name: "observed desired value only",
			twin: &pb.Twin{
				PropertyName:    testProperty,
				ObservedDesired: &pb.TwinProperty{Value: "20"},
			},
			wantExpected: strPtr("20"),
		},
		{
			name: "no values",
			twin: &pb.Twin{PropertyName: testProperty},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := CreateMessageTwinUpdate(tt.twin)
			if err != nil {
				t.Fatalf("CreateMessageTwinUpdate() error = %v", err)
			}

			var msg DeviceTwinUpdate
			if err := json.Unmarshal(payload, &msg); err != nil {
				t.Fatalf("failed to unmarshal payload %s: %v", payload, err)
			}
			if msg.Timestamp == 0 {
				t.Errorf("timestamp is not set in payload %s", payload)
			}
			twin, ok := msg.Twin[tt.twin.PropertyName]
			if !ok || twin == nil {
				t.Fatalf("payload %s has no twin %q", payload, tt.twin.PropertyName)
			}

			checkTwinValue(t, "expected", twin.Expected, tt.wantExpected)
			checkTwinValue(t, "actual", twin.Actual, tt.wantActual)
		})
	}
}

func checkTwinValue(t *testing.T, field string, got *types.TwinValue, want *string) {
	t.Helper()
	var gotValue *string
	if got != nil {
		gotValue = got.Value
	}
	switch {
	case want == nil && gotValue != nil:
		t.Errorf("%s = %q, want it to be omitted", field, *gotValue)
	case want != nil && gotValue == nil:
		t.Errorf("%s is missing, want %q", field, *want)
	case want != nil && *gotValue != *want:
		t.Errorf("%s = %q, want %q", field, *gotValue, *want)
	}
}

func strPtr(s string) *string {
	return &s
}
