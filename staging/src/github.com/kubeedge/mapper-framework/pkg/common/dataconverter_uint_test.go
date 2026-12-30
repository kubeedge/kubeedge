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

package common

import (
	"strconv"
	"testing"
)

func TestConvertToStringUnsigned(t *testing.T) {
	maxUint := ^uint(0)
	maxInt := maxUint >> 1
	maxIntString, aboveMaxIntString, maxUintString := "9223372036854775807", "9223372036854775808", "18446744073709551615"
	if strconv.IntSize == 32 {
		maxIntString, aboveMaxIntString, maxUintString = "2147483647", "2147483648", "4294967295"
	}

	tests := []struct {
		name  string
		value interface{}
		want  string
	}{
		{name: "uint zero", value: uint(0), want: "0"},
		{name: "uint at max int", value: maxInt, want: maxIntString},
		{name: "uint above max int", value: maxInt + 1, want: aboveMaxIntString},
		{name: "max uint", value: maxUint, want: maxUintString},
		{name: "max uint32", value: ^uint32(0), want: "4294967295"},
		{name: "max uint64", value: ^uint64(0), want: "18446744073709551615"},
		{name: "negative int", value: -1, want: "-1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ConvertToString(tt.value)
			if err != nil {
				t.Fatalf("ConvertToString(%T(%v)) returned error: %v", tt.value, tt.value, err)
			}
			if got != tt.want {
				t.Errorf("ConvertToString(%T(%v)) = %q, want %q", tt.value, tt.value, got, tt.want)
			}
		})
	}
}
