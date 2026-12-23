package parse

import (
	"testing"

	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	dmiapi "github.com/kubeedge/api/apis/dmi/v1beta1"
	"github.com/kubeedge/mapper-framework/pkg/common"
)

func TestBuildPropertiesAnomalyDetection(t *testing.T) {
	limit, err := anypb.New(wrapperspb.String("10"))
	if err != nil {
		t.Fatal(err)
	}
	anomaly := &dmiapi.AnomalyDetection{Data: map[string]*anypb.Any{"limit": limit}}
	mqtt := &dmiapi.PushMethodMQTT{Address: "tcp://127.0.0.1:1883", Topic: "temp"}

	tests := []struct {
		name        string
		push        *dmiapi.PushMethod
		wantMethod  string
		wantAnomaly bool
	}{
		{"push method and anomaly detection", &dmiapi.PushMethod{Mqtt: mqtt, AnomalyDetection: anomaly}, common.PushMethodMQTT, true},
		{"push method only", &dmiapi.PushMethod{Mqtt: mqtt}, common.PushMethodMQTT, false},
		{"anomaly detection only", &dmiapi.PushMethod{AnomalyDetection: anomaly}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			props := buildPropertiesFromGrpc(&dmiapi.Device{
				Name: "sensor",
				Spec: &dmiapi.DeviceSpec{
					DeviceModelReference: "model",
					Protocol:             &dmiapi.ProtocolConfig{ProtocolName: "modbus"},
					Properties: []*dmiapi.DeviceProperty{{
						Name:       "temp",
						Visitors:   &dmiapi.VisitorConfig{ProtocolName: "modbus", ConfigData: &dmiapi.CustomizedValue{}},
						PushMethod: tt.push,
					}},
				},
			})
			if len(props) != 1 {
				t.Fatalf("got %d properties, want 1", len(props))
			}
			got := props[0].PushMethod
			if got.MethodName != tt.wantMethod || got.AnomalyDetectionEnabled != tt.wantAnomaly {
				t.Errorf("method=%q anomaly=%v, want method=%q anomaly=%v", got.MethodName, got.AnomalyDetectionEnabled, tt.wantMethod, tt.wantAnomaly)
			}
		})
	}
}
