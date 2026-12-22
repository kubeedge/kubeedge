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
package helm

import (
	"io"
	"os"
	"strings"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/strvals"
	"sigs.k8s.io/yaml"
)

// Inspired by https://github.com/helm/helm/blob/v3.12.3/pkg/cli/values/options.go

// Options captures the different ways to specify values
type Options struct {
	ValueFiles    []string // -f/--values
	StringValues  []string // --set-string
	Values        []string // --set
	FileValues    []string // --set-file
	JSONValues    []string // --set-json
	LiteralValues []string // --set-literal
}

// MergeValues merges values from files specified via -f/--values and directly
// via --set-json, --set, --set-string, or --set-file, marshaling them to YAML
func (opts *Options) MergeValues() (map[string]interface{}, error) {
	base := map[string]interface{}{}

	// User specified a values files via -f/--values
	for _, filePath := range opts.ValueFiles {
		currentMap := map[string]interface{}{}

		bytes, err := readFile(filePath)
		if err != nil {
			return nil, err
		}

		if err := yaml.Unmarshal(bytes, &currentMap); err != nil {
			return nil, errors.Wrapf(err, "failed to parse %s", filePath)
		}
		// Merge with the previous map
		base = mergeMaps(base, currentMap)
	}

	// User specified a value via --set-json
	for _, value := range opts.JSONValues {
		if err := strvals.ParseJSON(value, base); err != nil {
			return nil, errors.Errorf("failed parsing --set-json data %s", value)
		}
	}

	// User specified a value via --set
	for _, value := range opts.Values {
		if err := strvals.ParseInto(value, base); err != nil {
			return nil, errors.Wrap(err, "failed parsing --set data")
		}
	}

	// User specified a value via --set-string
	for _, value := range opts.StringValues {
		if err := strvals.ParseIntoString(value, base); err != nil {
			return nil, errors.Wrap(err, "failed parsing --set-string data")
		}
	}

	// User specified a value via --set-file
	for _, value := range opts.FileValues {
		reader := func(rs []rune) (interface{}, error) {
			bytes, err := readFile(string(rs))
			if err != nil {
				return nil, err
			}
			return string(bytes), err
		}
		if err := strvals.ParseIntoFile(value, base, reader); err != nil {
			return nil, errors.Wrap(err, "failed parsing --set-file data")
		}
	}

	// User specified a value via --set-literal
	for _, value := range opts.LiteralValues {
		if err := strvals.ParseLiteralInto(value, base); err != nil {
			return nil, errors.Wrap(err, "failed parsing --set-literal data")
		}
	}

	return base, nil
}

func mergeMaps(a, b map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(a))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if v, ok := v.(map[string]interface{}); ok {
			if bv, ok := out[k]; ok {
				if bv, ok := bv.(map[string]interface{}); ok {
					out[k] = mergeMaps(bv, v)
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}

// readFile load a file from stdin, the local directory, or a remote file with a url.
func readFile(filePath string) ([]byte, error) {
	if strings.TrimSpace(filePath) == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(filePath)
}

// MergeSetsToBytes applies the --set values in sets to the YAML in data and
// returns the result as YAML.
func MergeSetsToBytes(data []byte, sets []string) ([]byte, error) {
	var valuesMap map[string]interface{}
	if err := yaml.Unmarshal(data, &valuesMap); err != nil {
		return nil, err
	}
	// Parse all the sets into an empty map first, as before, so that the same
	// sets return an error. Merging this map into the values replaces a whole
	// list for a set with a list index, so it is only used when the sets cannot
	// be parsed into the values below.
	setsMap := make(map[string]interface{})
	for _, set := range sets {
		if err := strvals.ParseInto(set, setsMap); err != nil {
			return nil, err
		}
	}
	mergedMap, ok := parseSetsIntoValues(valuesMap, sets)
	if !ok {
		mergedMap = mergeMaps(valuesMap, setsMap)
	}
	mergedData, err := yaml.Marshal(mergedMap)
	if err != nil {
		return nil, err
	}
	return mergedData, nil
}

// parseSetsIntoValues parses the sets into a copy of values, so that a set
// with a list index changes that element and keeps the rest of the list.
// strvals cannot parse a set into a value of another type, such as a.b=1 when
// a is null or a string, so those values are removed first and the set
// replaces them. It returns false if a set still cannot be parsed.
func parseSetsIntoValues(values map[string]interface{}, sets []string) (map[string]interface{}, bool) {
	merged, _ := copyValues(values).(map[string]interface{})
	for _, set := range sets {
		parsed, err := strvals.Parse(set)
		if err != nil {
			return nil, false
		}
		removeConflictingValues(merged, parsed)
		if err := strvals.ParseInto(set, merged); err != nil {
			return nil, false
		}
	}
	return merged, true
}

// copyValues returns a copy of v in which the maps and lists are copied, so
// that changing the copy does not change v.
func copyValues(v interface{}) interface{} {
	switch v := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for k, e := range v {
			out[k] = copyValues(e)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, e := range v {
			out[i] = copyValues(e)
		}
		return out
	default:
		return v
	}
}

// removeConflictingValues removes the values in dst that the values in src
// cannot be parsed into: a value that is not a map where src has a map, and a
// value that is not a list where src has a list.
func removeConflictingValues(dst, src map[string]interface{}) {
	for k, sv := range src {
		dv, ok := dst[k]
		if !ok {
			continue
		}
		switch sv := sv.(type) {
		case map[string]interface{}:
			if dm, ok := dv.(map[string]interface{}); ok {
				removeConflictingValues(dm, sv)
			} else {
				delete(dst, k)
			}
		case []interface{}:
			if dl, ok := dv.([]interface{}); ok {
				removeConflictingListValues(dl, sv)
			} else {
				delete(dst, k)
			}
		}
	}
}

// removeConflictingListValues does the same as removeConflictingValues for the
// elements of a list, setting an element that is not a list where src has a
// list to nil. An element that is not a map where src has a map does not need
// to be changed, because strvals replaces it.
func removeConflictingListValues(dst, src []interface{}) {
	for i, sv := range src {
		if i >= len(dst) {
			return
		}
		switch sv := sv.(type) {
		case map[string]interface{}:
			if dm, ok := dst[i].(map[string]interface{}); ok {
				removeConflictingValues(dm, sv)
			}
		case []interface{}:
			if dl, ok := dst[i].([]interface{}); ok {
				removeConflictingListValues(dl, sv)
			} else {
				dst[i] = nil
			}
		}
	}
}
