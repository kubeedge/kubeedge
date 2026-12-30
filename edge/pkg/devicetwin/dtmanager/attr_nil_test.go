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

package dtmanager

import (
	"sync"
	"testing"

	"github.com/kubeedge/beehive/pkg/common"
	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	"github.com/kubeedge/kubeedge/edge/pkg/devicetwin/dtcontext"
	"github.com/kubeedge/kubeedge/edge/pkg/devicetwin/dttype"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/mocks"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

// setupNilAttrTest stores a device and replaces the device service with a mock
// that records the attribute deletes written to the database.
func setupNilAttrTest(t *testing.T, deviceID string) (*dtcontext.DTContext, *[]models.DeviceDelete) {
	t.Helper()
	beehiveContext.InitContext([]string{common.MsgCtxTypeChannel})
	context, err := dtcontext.InitDTContext()
	if err != nil {
		t.Fatalf("init device twin context: %v", err)
	}
	var mutex sync.Mutex
	context.DeviceMutex.Store(deviceID, &mutex)
	context.DeviceList.Store(deviceID, &dttype.Device{ID: deviceID, Attributes: make(map[string]*dttype.MsgAttr)})

	deleted := &[]models.DeviceDelete{}
	mockService := mocks.NewMockDeviceService()
	mockService.DeviceAttrTransFunc = func(adds []models.DeviceAttr, deletes []models.DeviceDelete, updates []models.DeviceAttrUpdate) error {
		*deleted = append(*deleted, deletes...)
		return nil
	}
	original := DeviceServiceFactory
	DeviceServiceFactory = func() interface {
		UpdateDeviceFields(deviceID string, cols map[string]interface{}) error
		DeviceAttrTrans(adds []models.DeviceAttr, deletes []models.DeviceDelete, updates []models.DeviceAttrUpdate) error
	} {
		return mockService
	}
	t.Cleanup(func() { DeviceServiceFactory = original })
	return context, deleted
}

func updateDeviceAttributes(context *dtcontext.DTContext, deviceID, body string) error {
	return dealDeviceAttrUpdate(context, deviceID, &model.Message{Content: []byte(body)})
}

func deviceAttributes(t *testing.T, context *dtcontext.DTContext, deviceID string) map[string]*dttype.MsgAttr {
	t.Helper()
	device, ok := context.GetDevice(deviceID)
	if !ok {
		t.Fatalf("device %s not found", deviceID)
	}
	return device.Attributes
}

// An attribute added without "optional" is stored with a nil Optional. Deleting
// it later with a null value must treat it as optional instead of panicking.
func TestDealDeviceAttrUpdateDeleteAttrWithoutOptional(t *testing.T) {
	const deviceID = "device-delete-without-optional"
	context, deleted := setupNilAttrTest(t, deviceID)

	if err := updateDeviceAttributes(context, deviceID, `{"attributes":{"a":{"value":"1"}}}`); err != nil {
		t.Fatalf("add attribute: %v", err)
	}
	if attr := deviceAttributes(t, context, deviceID)["a"]; attr == nil || attr.Optional != nil {
		t.Fatalf("expected attribute a to be stored without optional, got %+v", attr)
	}

	if err := updateDeviceAttributes(context, deviceID, `{"attributes":{"a":null}}`); err != nil {
		t.Fatalf("delete attribute: %v", err)
	}
	if _, ok := deviceAttributes(t, context, deviceID)["a"]; ok {
		t.Errorf("attribute a is still cached after it was deleted")
	}
	if len(*deleted) != 1 || (*deleted)[0].Name != "a" {
		t.Errorf("database deletes = %+v, want one delete of attribute a", *deleted)
	}
}

// A null value for an attribute the device does not have must be ignored.
func TestDealDeviceAttrUpdateNullUnknownAttr(t *testing.T) {
	const deviceID = "device-null-unknown"
	context, deleted := setupNilAttrTest(t, deviceID)

	if err := updateDeviceAttributes(context, deviceID, `{"attributes":{"missing":null}}`); err != nil {
		t.Fatalf("update with null unknown attribute: %v", err)
	}
	if _, ok := deviceAttributes(t, context, deviceID)["missing"]; ok {
		t.Errorf("null attribute missing was added to the device")
	}
	if len(*deleted) != 0 {
		t.Errorf("database deletes = %+v, want none", *deleted)
	}
}

// Changing "optional" on an attribute stored without "optional" must not panic.
func TestDealDeviceAttrUpdateOptionalChangeWithoutOptional(t *testing.T) {
	const deviceID = "device-optional-change"
	context, _ := setupNilAttrTest(t, deviceID)

	if err := updateDeviceAttributes(context, deviceID, `{"attributes":{"a":{"value":"1"}}}`); err != nil {
		t.Fatalf("add attribute: %v", err)
	}
	if err := updateDeviceAttributes(context, deviceID, `{"attributes":{"a":{"value":"1","optional":false}}}`); err != nil {
		t.Fatalf("change optional: %v", err)
	}
	attr := deviceAttributes(t, context, deviceID)["a"]
	if attr == nil || attr.Optional == nil || *attr.Optional {
		t.Errorf("attribute a = %+v, want optional=false", attr)
	}
}

// An attribute marked optional=false is still kept when a null value arrives.
func TestDealMsgAttrNullKeepsRequiredAttr(t *testing.T) {
	const deviceID = "device-required-attr"
	context, _ := setupNilAttrTest(t, deviceID)
	required := false
	deviceAttributes(t, context, deviceID)["a"] = &dttype.MsgAttr{Value: "1", Optional: &required}

	result := DealMsgAttr(context, deviceID, map[string]*dttype.MsgAttr{"a": nil}, 0)
	if len(result.Delete) != 0 {
		t.Errorf("deletes = %+v, want none for a required attribute", result.Delete)
	}
	if _, ok := deviceAttributes(t, context, deviceID)["a"]; !ok {
		t.Errorf("required attribute a was deleted")
	}
}

// A membership detail (dealType 1) that lists a null attribute must not panic.
func TestDealMsgAttrNullAttrInDetail(t *testing.T) {
	const deviceID = "device-detail-null"
	context, _ := setupNilAttrTest(t, deviceID)
	deviceAttributes(t, context, deviceID)["a"] = &dttype.MsgAttr{Value: "1"}

	result := DealMsgAttr(context, deviceID, map[string]*dttype.MsgAttr{"a": nil, "b": nil}, 1)
	if result.Err != nil {
		t.Errorf("DealMsgAttr error = %v", result.Err)
	}
	if _, ok := deviceAttributes(t, context, deviceID)["b"]; ok {
		t.Errorf("null attribute b was added to the device")
	}
}
