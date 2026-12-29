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

package keadmset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMayHideField(t *testing.T) {
	for value, want := range map[string]bool{
		"abc==":               false,
		`a"b=`:                false,
		`a"b,c`:               false,
		`"abc,def=ghi"`:       false,
		"{a=b,c=d}":           false,
		`{"a":"}","b":"c=d"}`: false,
		`a"b,user=c`:          true,
		`a"b,user=c"d`:        true,
		`"a"b"c,user=d"e`:     true,
		"a{b,user=c}d":        true,
		`"a,user=b`:           true,
		"{a,user=b":           true,
		"{a,user={b}":         true,
	} {
		assert.Equal(t, want, MayHideField(value), value)
	}
}
