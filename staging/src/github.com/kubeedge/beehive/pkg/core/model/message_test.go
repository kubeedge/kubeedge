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

package model

import (
	"fmt"
	"strings"
	"testing"
)

func TestMessageFormatHidesContent(t *testing.T) {
	msg := NewMessage("").
		BuildRouter("source", "group", "default/secret/name", QueryOperation).
		FillBody("s3cret")

	for _, format := range []string{"%v", "%+v", "%s"} {
		for _, arg := range []interface{}{msg, *msg} {
			got := fmt.Sprintf(format, arg)
			if strings.Contains(got, "s3cret") {
				t.Errorf("%s of %T prints the content: %s", format, arg, got)
			}
			for _, want := range []string{msg.GetID(), msg.GetResource(), msg.GetOperation()} {
				if !strings.Contains(got, want) {
					t.Errorf("%s of %T misses %q: %s", format, arg, want, got)
				}
			}
		}
	}
}
