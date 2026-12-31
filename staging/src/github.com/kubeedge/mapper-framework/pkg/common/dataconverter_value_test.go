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
	"reflect"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestDecodeAnyValueNested(t *testing.T) {
	for _, want := range []interface{}{
		map[string]interface{}{"port": "/dev/ttyS0", "baud": float64(9600)},
		[]interface{}{float64(1), float64(2)},
		nil,
	} {
		value, err := structpb.NewValue(want)
		if err != nil {
			t.Fatal(err)
		}
		anyValue, err := anypb.New(value)
		if err != nil {
			t.Fatal(err)
		}

		got, err := DecodeAnyValue(anyValue)
		if err != nil {
			t.Fatalf("DecodeAnyValue(%v): %v", want, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("DecodeAnyValue() = %#v, want %#v", got, want)
		}
	}
}
