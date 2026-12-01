/*
Copyright 2024 The KubeEdge Authors.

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

package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/kubeedge/api/apis/devices/v1beta1"
	crdClientset "github.com/kubeedge/api/client/clientset/versioned"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/cloud/pkg/devicecontroller/manager"
	"github.com/kubeedge/kubeedge/cloud/pkg/devicecontroller/types"
)

func TestNewUpstreamController(t *testing.T) {
	assert := assert.New(t)

	dc := &DownstreamController{}
	uc, err := NewUpstreamController(dc)
	assert.NoError(err)
	assert.NotNil(uc)

	assert.NotNil(uc.messageLayer)
	assert.NotNil(uc.dc)
	assert.Equal(dc, uc.dc)

	// Channels are not initialized (they should be initialized in Start())
	assert.Nil(uc.deviceTwinsChan)
	assert.Nil(uc.deviceStatesChan)
}

func TestFindOrCreateTwinByName(t *testing.T) {
	assert := assert.New(t)

	tests := []struct {
		name       string
		twinName   string
		properties []v1beta1.DeviceProperty
		status     *DeviceStatus
		expected   *v1beta1.Twin
	}{
		{
			name:     "finding existing twin",
			twinName: "temperature",
			properties: []v1beta1.DeviceProperty{
				{
					Name: "temperature",
				},
			},
			status: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{
						{
							PropertyName: "temperature",
							Reported: v1beta1.TwinProperty{
								Value: "25",
							},
						},
					},
				},
			},
			expected: &v1beta1.Twin{
				PropertyName: "temperature",
				Reported: v1beta1.TwinProperty{
					Value: "25",
				},
			},
		},
		{
			name:     "creating new twin",
			twinName: "humidity",
			properties: []v1beta1.DeviceProperty{
				{
					Name: "humidity",
				},
			},
			status: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{},
				},
			},
			expected: &v1beta1.Twin{
				PropertyName: "humidity",
			},
		},
		{
			name:     "property not found",
			twinName: "nonexistent",
			properties: []v1beta1.DeviceProperty{
				{
					Name: "temperature",
				},
			},
			status: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{},
				},
			},
			expected: nil,
		},
		{
			name:     "multiple properties",
			twinName: "temperature",
			properties: []v1beta1.DeviceProperty{
				{
					Name: "humidity",
				},
				{
					Name: "temperature",
				},
			},
			status: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{
						{
							PropertyName: "humidity",
							Reported: v1beta1.TwinProperty{
								Value: "60",
							},
						},
					},
				},
			},
			expected: &v1beta1.Twin{
				PropertyName: "temperature",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := findOrCreateTwinByName(tt.twinName, tt.properties, tt.status)
			if tt.expected == nil {
				assert.Nil(result)
			} else {
				assert.Equal(tt.expected.PropertyName, result.PropertyName)
				if tt.expected.Reported.Value != "" {
					assert.Equal(tt.expected.Reported, result.Reported)
				}
				// Verify twin was added to DeviceStatus if created
				if len(tt.status.Status.Twins) > 0 {
					found := false
					for _, twin := range tt.status.Status.Twins {
						if twin.PropertyName == tt.twinName {
							found = true
							break
						}
					}
					assert.True(found)
				}
			}
		})
	}
}

func TestFindTwinByName(t *testing.T) {
	tests := []struct {
		name         string
		twinName     string
		deviceStatus *DeviceStatus
		expected     *v1beta1.Twin
	}{
		{
			name:     "twin exists",
			twinName: "temperature",
			deviceStatus: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{
						{
							PropertyName: "temperature",
							Reported: v1beta1.TwinProperty{
								Value: "25",
							},
						},
						{
							PropertyName: "humidity",
							Reported: v1beta1.TwinProperty{
								Value: "60",
							},
						},
					},
				},
			},
			expected: &v1beta1.Twin{
				PropertyName: "temperature",
				Reported: v1beta1.TwinProperty{
					Value: "25",
				},
			},
		},
		{
			name:     "twin doesn't exist",
			twinName: "pressure",
			deviceStatus: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{
						{
							PropertyName: "temperature",
							Reported: v1beta1.TwinProperty{
								Value: "25",
							},
						},
					},
				},
			},
			expected: nil,
		},
		{
			name:     "device status is nil",
			twinName: "temperature",
			deviceStatus: &DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{},
			},
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := findTwinByName(tt.twinName, tt.deviceStatus)
			if tt.expected == nil {
				assert.Nil(t, result)
			} else {
				assert.Equal(t, tt.expected.PropertyName, result.PropertyName)
				assert.Equal(t, tt.expected.Reported, result.Reported)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type noopMessageLayer struct{}

func (noopMessageLayer) Send(model.Message) error        { return nil }
func (noopMessageLayer) Receive() (model.Message, error) { return model.Message{}, nil }
func (noopMessageLayer) Response(model.Message) error    { return nil }

func TestConcurrentDeviceStatusAndTwinUpdates(t *testing.T) {
	crdClient, err := crdClientset.NewForConfig(&rest.Config{
		Host: "http://localhost",
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString("{}")),
			}, nil
		}),
	})
	require.NoError(t, err)

	dc := &DownstreamController{
		deviceManager:       &manager.DeviceManager{},
		deviceStatusManager: &manager.DeviceStatusManager{},
	}
	device := &v1beta1.Device{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "dev1",
		},
		Spec: v1beta1.DeviceSpec{
			Properties: []v1beta1.DeviceProperty{
				{Name: "temp"},
				{Name: "humidity"},
			},
		},
	}
	dc.deviceManager.Device.Store("default/dev1", device)

	initialStatus := &v1beta1.DeviceStatus{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "dev1",
		},
		Status: v1beta1.DeviceStatusStatus{
			State: "unknown",
			Twins: []v1beta1.Twin{
				{
					PropertyName: "temp",
					Reported: v1beta1.TwinProperty{
						Value:    "0",
						Metadata: map[string]string{"type": "int"},
					},
				},
				{
					PropertyName: "humidity",
					Reported: v1beta1.TwinProperty{
						Value:    "0",
						Metadata: map[string]string{"type": "int"},
					},
				},
			},
		},
	}
	dc.deviceStatusManager.DeviceStatus.Store("default/dev1", initialStatus)

	uc := &UpstreamController{
		crdClient:    crdClient,
		messageLayer: noopMessageLayer{},
		dc:           dc,
	}

	resource := fmt.Sprintf("node/edge-node/device/%s/%s/twin/edge_updated", "default", "dev1")
	statePayload, err := json.Marshal(types.DeviceStateUpdate{
		Device: types.Device{
			State:          "online",
			LastOnlineTime: "1000",
		},
	})
	require.NoError(t, err)

	tempVal := "25"
	humVal := "60"
	twinPayload, err := json.Marshal(types.DeviceTwinUpdate{
		Twin: map[string]*types.MsgTwin{
			"temp": {
				Actual:   &types.TwinValue{Value: &tempVal, Metadata: &types.ValueMetadata{Timestamp: 1001}},
				Metadata: &types.TypeMetadata{Type: "int"},
			},
			"humidity": {
				Actual:   &types.TwinValue{Value: &humVal, Metadata: &types.ValueMetadata{Timestamp: 1002}},
				Metadata: &types.TypeMetadata{Type: "int"},
			},
		},
	})
	require.NoError(t, err)

	stateMsg := model.NewMessage("").BuildRouter("", "", resource, model.UpdateOperation).FillBody(statePayload)
	twinMsg := model.NewMessage("").BuildRouter("", "", resource, model.UpdateOperation).FillBody(twinPayload)

	const workers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			if idx%2 == 0 {
				uc.handleDeviceStateUpdate(*stateMsg)
			} else {
				uc.handleDeviceTwinUpdate(*twinMsg)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	// Original pointer seeded into cache must remain untouched.
	assert.Equal(t, "unknown", initialStatus.Status.State)
	assert.Equal(t, "0", initialStatus.Status.Twins[0].Reported.Value)
	assert.Equal(t, "0", initialStatus.Status.Twins[1].Reported.Value)

	// Final cached DeviceStatus must preserve both state and twin updates.
	val, exists := dc.deviceStatusManager.DeviceStatus.Load("default/dev1")
	require.True(t, exists)
	finalStatus := val.(*v1beta1.DeviceStatus)
	assert.Equal(t, "online", finalStatus.Status.State)
	assert.Equal(t, "1000", finalStatus.Status.LastOnlineTime)
	byName := make(map[string]string, len(finalStatus.Status.Twins))
	for _, twin := range finalStatus.Status.Twins {
		byName[twin.PropertyName] = twin.Reported.Value
	}
	assert.Equal(t, "25", byName["temp"])
	assert.Equal(t, "60", byName["humidity"])
}
