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
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/mocks"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

type attrUpdateResult struct {
	err       error
	recovered interface{}
}

// runAttrUpdate runs an update and fails the test if it does not return in time.
func runAttrUpdate(t *testing.T, update func() error) attrUpdateResult {
	t.Helper()
	done := make(chan attrUpdateResult, 1)
	go func() {
		var result attrUpdateResult
		defer func() {
			result.recovered = recover()
			done <- result
		}()
		result.err = update()
	}()
	select {
	case result := <-done:
		return result
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for device attribute update; the device lock may not have been released")
		return attrUpdateResult{}
	}
}

// After a panic or a database error, the device lock must be released so that
// the next update for the same device goes through.
func TestDealDeviceAttrUpdateReleasesLock(t *testing.T) {
	for _, name := range []string{"panic", "database error"} {
		t.Run(name, func(t *testing.T) {
			deviceID := fmt.Sprintf("device-lock-%s", name)
			context, _ := setupNilAttrTest(t, deviceID)

			mockService := mocks.NewMockDeviceService()
			failing := true
			dbErrors := 0
			mockService.DeviceAttrTransFunc = func(adds []models.DeviceAttr, deletes []models.DeviceDelete, updates []models.DeviceAttrUpdate) error {
				if failing && name == "database error" {
					dbErrors++
					return errors.New("database write failed")
				}
				return nil
			}
			DeviceServiceFactory = func() interface {
				UpdateDeviceFields(deviceID string, cols map[string]interface{}) error
				DeviceAttrTrans(adds []models.DeviceAttr, deletes []models.DeviceDelete, updates []models.DeviceAttrUpdate) error
			} {
				return mockService
			}
			originalMembership := MembershipServiceFactory
			MembershipServiceFactory = func() interface {
				AddDeviceTrans(adds []models.Device, addAttrs []models.DeviceAttr, addTwins []models.DeviceTwin) error
				DeleteDeviceTrans(deletes []string) error
				QueryDevice(key string, condition string) ([]models.Device, error)
				QueryDeviceAttr(key, condition string) (*[]models.DeviceAttr, error)
				QueryDeviceTwin(key, condition string) (*[]models.DeviceTwin, error)
			} {
				return mockService
			}
			t.Cleanup(func() { MembershipServiceFactory = originalMembership })

			if name == "panic" {
				// A nil stored attribute makes DealMsgAttr panic while the lock is held.
				deviceAttributes(t, context, deviceID)["a"] = nil
			}

			first := runAttrUpdate(t, func() error {
				return updateDeviceAttributes(context, deviceID, `{"attributes":{"a":{"value":"1"}}}`)
			})
			if name == "panic" {
				if first.recovered == nil {
					t.Fatal("expected the first update to panic")
				}
				delete(deviceAttributes(t, context, deviceID), "a")
			} else {
				if dbErrors == 0 {
					t.Fatal("expected the first update to encounter a database error")
				}
				if first.recovered != nil {
					t.Fatalf("unexpected panic: %v", first.recovered)
				}
				if first.err != nil {
					t.Fatalf("first update returned an error: %v", first.err)
				}
			}
			failing = false

			next := runAttrUpdate(t, func() error {
				return updateDeviceAttributes(context, deviceID, `{"attributes":{"a":{"value":"2"}}}`)
			})
			if next.recovered != nil {
				t.Fatalf("next update panicked: %v", next.recovered)
			}
			if next.err != nil {
				t.Fatalf("next update returned an error: %v", next.err)
			}
			attr, ok := deviceAttributes(t, context, deviceID)["a"]
			if !ok || attr == nil || attr.Value != "2" {
				t.Errorf("attribute a = %+v, want value 2", attr)
			}
		})
	}
}
