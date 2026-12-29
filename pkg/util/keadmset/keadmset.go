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

// Package keadmset has what keadm --set and its caller in edgecore must agree on.
package keadmset

import (
	"regexp"
	"strings"
)

// EqualsSignHelp is in the help of keadm config-update --set. Edgecore looks for it there:
// a keadm without it skips a value with an equals sign and still succeeds.
const EqualsSignHelp = "a value can have equals signs"

// enclosed matches a value that is wholly in double quotes or in braces.
var enclosed = regexp.MustCompile(`^\s*("[^"]*"|\{([^"{}]|"[^"]*")*\})\s*$`)

// MayHideField returns whether a double quote or brace inside the value may have taken in
// a field after it: the value has a comma and then an equals sign, but is not enclosed.
func MayHideField(value string) bool {
	_, rest, _ := strings.Cut(value, ",")
	return strings.Contains(rest, "=") && !enclosed.MatchString(value)
}
