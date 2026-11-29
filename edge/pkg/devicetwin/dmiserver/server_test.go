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
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	pb "github.com/kubeedge/api/apis/dmi/v1beta1"
	"github.com/kubeedge/kubeedge/edge/pkg/devicetwin/dmicache"
)

func TestMapperRegisterNotLimitedByReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(dmicache.NewDMICache())
		ctx := context.Background()
		register := func() error {
			_, err := s.MapperRegister(ctx, &pb.MapperRegisterRequest{Mapper: &pb.MapperInfo{Name: "test-mapper"}})
			return err
		}
		status := func() error {
			_, err := s.ReportDeviceStatus(ctx, &pb.ReportDeviceStatusRequest{})
			return err
		}
		states := func() error {
			_, err := s.ReportDeviceStates(ctx, &pb.ReportDeviceStatesRequest{})
			return err
		}
		expect := func(name string, call func() error, wantLimited bool) {
			t.Helper()
			err := call()
			if limited := err != nil && strings.Contains(err.Error(), "too many request"); limited != wantLimited {
				t.Fatalf("%s: rate limited = %v, want %v (err: %v)", name, limited, wantLimited, err)
			}
		}

		for i := 0; i < Burst; i++ {
			expect("device status report", status, false)
		}
		expect("device states report", states, true)
		for i := 0; i < Burst; i++ {
			expect("mapper register", register, false)
		}
		expect("mapper register", register, true)

		time.Sleep(time.Second)
		expect("mapper register after 1s", register, false)
		expect("second mapper register after 1s", register, true)
		expect("device states report after 1s", states, false)
		expect("device status report after 1s", status, true)
	})
}
