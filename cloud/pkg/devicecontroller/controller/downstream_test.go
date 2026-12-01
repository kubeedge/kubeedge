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
	"testing"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kubeedge/api/apis/devices/v1beta1"
	"github.com/kubeedge/kubeedge/cloud/pkg/devicecontroller/manager"
)

func TestRemoveTwinWithNameChanged(t *testing.T) {
	tests := []struct {
		name         string
		device       *v1beta1.Device
		deviceStatus *v1beta1.DeviceStatus
		expected     []v1beta1.Twin
	}{
		{
			name: "Remove twin with changed property name",
			device: &v1beta1.Device{
				Spec: v1beta1.DeviceSpec{
					Properties: []v1beta1.DeviceProperty{
						{
							Name: "temp",
						},
						{
							Name: "humidity",
						},
					},
				},
			},
			deviceStatus: &v1beta1.DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{
						{
							PropertyName: "temp",
							Reported: v1beta1.TwinProperty{
								Value: "25",
							},
						},
						{
							PropertyName: "pressure", // This will be removed
							Reported: v1beta1.TwinProperty{
								Value: "1000",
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
			expected: []v1beta1.Twin{
				{
					PropertyName: "temp",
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
		{
			name: "No twins to remove",
			device: &v1beta1.Device{
				Spec: v1beta1.DeviceSpec{
					Properties: []v1beta1.DeviceProperty{
						{
							Name: "temp",
						},
					},
				},
			},
			deviceStatus: &v1beta1.DeviceStatus{
				Status: v1beta1.DeviceStatusStatus{
					Twins: []v1beta1.Twin{
						{
							PropertyName: "temp",
							Reported: v1beta1.TwinProperty{
								Value: "25",
							},
						},
					},
				},
			},
			expected: []v1beta1.Twin{
				{
					PropertyName: "temp",
					Reported: v1beta1.TwinProperty{
						Value: "25",
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			removeTwinWithNameChanged(tt.deviceStatus, tt.device)
			assert.Equal(t, tt.expected, tt.deviceStatus.Status.Twins)
		})
	}
}

func TestDeviceStatusInformerDoesNotMutateOriginal(t *testing.T) {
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
			Properties: []v1beta1.DeviceProperty{{Name: "temp"}},
		},
	}
	dc.deviceManager.Device.Store("default/dev1", device)

	incoming := &v1beta1.DeviceStatus{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "dev1",
		},
		Status: v1beta1.DeviceStatusStatus{
			Twins: []v1beta1.Twin{
				{PropertyName: "temp", Reported: v1beta1.TwinProperty{Value: "25"}},
				{PropertyName: "stale", Reported: v1beta1.TwinProperty{Value: "99"}},
			},
		},
	}

	dc.deviceStatusAdded(incoming)
	storedAfterAdd, err := dc.getOrCreateDeviceStatusForDevice(device)
	assert.NoError(t, err)
	assert.NotSame(t, incoming, storedAfterAdd)

	dc.deviceStatusUpdated(incoming)
	// Original informer object must remain untouched.
	assert.Len(t, incoming.Status.Twins, 2)

	storedAfterUpdate, err := dc.getOrCreateDeviceStatusForDevice(device)
	assert.NoError(t, err)
	assert.Len(t, storedAfterUpdate.Status.Twins, 1)
	assert.Equal(t, "temp", storedAfterUpdate.Status.Twins[0].PropertyName)

	// Mutating the returned copy must not mutate the cached value.
	storedAfterUpdate.Status.State = "mutated"
	reloaded, err := dc.getOrCreateDeviceStatusForDevice(device)
	assert.NoError(t, err)
	assert.Empty(t, reloaded.Status.State)
}
