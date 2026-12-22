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
	"os"
	"reflect"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestOptionsWithEmptyValues(t *testing.T) {
	opts := &Options{}
	values, err := opts.MergeValues()
	if err != nil {
		t.Fatalf("Unexpected error with empty options: %v", err)
	}
	if len(values) != 0 {
		t.Errorf("Expected empty map, got %v", values)
	}
}

func TestOptionsWithMultipleValueTypes(t *testing.T) {
	jsonFile, err := os.CreateTemp("", "test-json-*.json")
	if err != nil {
		t.Fatalf("Failed to create temp JSON file: %v", err)
	}
	defer os.Remove(jsonFile.Name())
	_, err = jsonFile.Write([]byte(`{"key": "value"}`))
	if err != nil {
		t.Fatalf("Failed to write to temp JSON file: %v", err)
	}
	jsonFile.Close()

	yamlFile, err := os.CreateTemp("", "test-yaml-*.yaml")
	if err != nil {
		t.Fatalf("Failed to create temp YAML file: %v", err)
	}
	defer os.Remove(yamlFile.Name())
	_, err = yamlFile.Write([]byte(`base:
  key: value`))
	if err != nil {
		t.Fatalf("Failed to write to temp YAML file: %v", err)
	}
	yamlFile.Close()

	opts := &Options{
		ValueFiles:    []string{yamlFile.Name()},
		Values:        []string{"set.key=value"},
		StringValues:  []string{"string.key=value"},
		FileValues:    []string{`file.content=` + jsonFile.Name()},
		LiteralValues: []string{"literal.key=value"},
	}

	values, err := opts.MergeValues()
	if err != nil {
		t.Fatalf("Unexpected error merging multiple value types: %v", err)
	}

	expectedKeys := []string{"base", "set", "string", "file", "literal"}
	for _, key := range expectedKeys {
		if _, exists := values[key]; !exists {
			t.Errorf("Expected key %s to exist in merged values", key)
		}
	}
}

func TestReadFileFromStdin(t *testing.T) {
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()

	r, w, _ := os.Pipe()
	os.Stdin = r

	go func() {
		if _, err := w.Write([]byte("test stdin content")); err != nil {
			t.Error("Failed to write to pipe:", err)
		}
		w.Close()
	}()

	content, err := readFile("-")
	if err != nil {
		t.Fatalf("Unexpected error reading from stdin: %v", err)
	}

	if string(content) != "test stdin content" {
		t.Errorf("Unexpected stdin content: got %s, want 'test stdin content'", string(content))
	}
}

func TestMergeMapEdgeCases(t *testing.T) {
	testCases := []struct {
		name     string
		mapA     map[string]interface{}
		mapB     map[string]interface{}
		expected map[string]interface{}
	}{
		{
			name:     "Empty maps",
			mapA:     map[string]interface{}{},
			mapB:     map[string]interface{}{},
			expected: map[string]interface{}{},
		},
		{
			name: "Overwriting nested map with new values",
			mapA: map[string]interface{}{
				"nested": map[string]interface{}{"key1": "value1"},
			},
			mapB: map[string]interface{}{
				"nested": "simple_value",
			},
			expected: map[string]interface{}{
				"nested": "simple_value",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := mergeMaps(tc.mapA, tc.mapB)
			if !reflect.DeepEqual(result, tc.expected) {
				t.Errorf("mergeMaps() = %v, want %v", result, tc.expected)
			}
		})
	}
}

func TestErrorCases(t *testing.T) {
	testCases := []struct {
		name        string
		opts        *Options
		expectError bool
	}{
		{
			name: "Invalid JSON input",
			opts: &Options{
				JSONValues: []string{"{invalid json}"},
			},
			expectError: true,
		},
		{
			name: "Invalid set input",
			opts: &Options{
				Values: []string{"invalid set format"},
			},
			expectError: true,
		},
		{
			name: "Non-existent file",
			opts: &Options{
				ValueFiles: []string{"/path/to/non/existent/file"},
			},
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.opts.MergeValues()
			if (err != nil) != tc.expectError {
				t.Errorf("MergeValues() error = %v, wantErr %v", err, tc.expectError)
			}
		})
	}
}
func TestMergeValues(t *testing.T) {
	nestedMap := map[string]interface{}{
		"foo": "bar",
		"baz": map[string]string{
			"cool": "stuff",
		},
	}
	anotherNestedMap := map[string]interface{}{
		"foo": "bar",
		"baz": map[string]string{
			"cool":    "things",
			"awesome": "stuff",
		},
	}
	flatMap := map[string]interface{}{
		"foo": "bar",
		"baz": "stuff",
	}
	anotherFlatMap := map[string]interface{}{
		"testing": "fun",
	}

	testMap := mergeMaps(flatMap, nestedMap)
	equal := reflect.DeepEqual(testMap, nestedMap)
	if !equal {
		t.Fatalf("Expected a nested map to overwrite a flat value. Expected: %v, got %v", nestedMap, testMap)
	}

	testMap = mergeMaps(nestedMap, flatMap)
	equal = reflect.DeepEqual(testMap, flatMap)
	if !equal {
		t.Fatalf("Expected a flat value to overwrite a map. Expected: %v, got %v", flatMap, testMap)
	}

	testMap = mergeMaps(nestedMap, anotherNestedMap)
	equal = reflect.DeepEqual(testMap, anotherNestedMap)
	if !equal {
		t.Fatalf("Expected a nested map to overwrite another nested map. Expected: %v, got %v", anotherNestedMap, testMap)
	}

	testMap = mergeMaps(anotherFlatMap, anotherNestedMap)
	expectedMap := map[string]interface{}{
		"testing": "fun",
		"foo":     "bar",
		"baz": map[string]string{
			"cool":    "things",
			"awesome": "stuff",
		},
	}
	equal = reflect.DeepEqual(testMap, expectedMap)
	if !equal {
		t.Fatalf("Expected a map with different keys to merge properly with another map. Expected: %v, got %v", expectedMap, testMap)
	}
}

func TestReadFile(t *testing.T) {
	filePath := "%a.txt"
	_, err := readFile(filePath)
	if err == nil {
		t.Fatalf("Expected error when has special strings")
	}
}

func TestMergeSetsToBytes(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		sets    []string
		wantMap map[string]interface{}
		wantErr bool
	}{
		{
			name:    "merge with additional key",
			data:    []byte("foo: bar\n"),
			sets:    []string{"baz=qux"},
			wantMap: map[string]interface{}{"foo": "bar", "baz": "qux"},
		},
		{
			name:    "override existing key",
			data:    []byte("foo: bar\n"),
			sets:    []string{"foo=new"},
			wantMap: map[string]interface{}{"foo": "new"},
		},
		{
			name: "nested key merge",
			data: []byte("a:\n  b: 1\n"),
			sets: []string{"a.c=2"},
			wantMap: map[string]interface{}{
				"a": map[string]interface{}{
					"b": float64(1),
					"c": float64(2),
				},
			},
		},
		{
			name:    "empty data with sets",
			data:    []byte("{}\n"),
			sets:    []string{"key=value"},
			wantMap: map[string]interface{}{"key": "value"},
		},
		{
			name:    "empty sets, data unchanged",
			data:    []byte("foo: bar\n"),
			sets:    nil,
			wantMap: map[string]interface{}{"foo": "bar"},
		},
		{
			name:    "invalid yaml data",
			data:    []byte("invalid: : yaml"),
			sets:    nil,
			wantErr: true,
		},
		{
			name:    "invalid set format",
			data:    []byte("foo: bar\n"),
			sets:    []string{"invalid set without equals"},
			wantErr: true,
		},
		{
			name:    "multiple sets",
			data:    []byte("existing: value\n"),
			sets:    []string{"new1=val1", "new2=val2"},
			wantMap: map[string]interface{}{"existing": "value", "new1": "val1", "new2": "val2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotBytes, err := MergeSetsToBytes(tt.data, tt.sets)
			if (err != nil) != tt.wantErr {
				t.Fatalf("MergeSetsToBytes() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			var gotMap map[string]interface{}
			if err := yaml.Unmarshal(gotBytes, &gotMap); err != nil {
				t.Fatalf("failed to unmarshal result: %v", err)
			}
			if !reflect.DeepEqual(gotMap, tt.wantMap) {
				t.Errorf("MergeSetsToBytes() gotMap = %v, want %v", gotMap, tt.wantMap)
			}
		})
	}
}

func TestMergeSetsToBytesKeepsListElements(t *testing.T) {
	data := []byte(`
clusterDNS:
- 10.96.0.10
- 10.96.0.11
registerWithTaints:
- effect: NoSchedule
  key: node-role.kubernetes.io/edge
`)
	taint := map[string]interface{}{"effect": "NoSchedule", "key": "node-role.kubernetes.io/edge"}

	tests := []struct {
		name string
		sets []string
		want map[string]interface{}
	}{
		{
			name: "set one element of an existing list",
			sets: []string{"clusterDNS[1]=169.254.96.16"},
			want: map[string]interface{}{
				"clusterDNS":         []interface{}{"10.96.0.10", "169.254.96.16"},
				"registerWithTaints": []interface{}{taint},
			},
		},
		{
			name: "set one field of an existing list element",
			sets: []string{"registerWithTaints[0].effect=NoExecute"},
			want: map[string]interface{}{
				"clusterDNS": []interface{}{"10.96.0.10", "10.96.0.11"},
				"registerWithTaints": []interface{}{
					map[string]interface{}{"effect": "NoExecute", "key": "node-role.kubernetes.io/edge"},
				},
			},
		},
		{
			name: "set one field of an existing list element to an empty value",
			sets: []string{"registerWithTaints[0].effect="},
			want: map[string]interface{}{
				"clusterDNS": []interface{}{"10.96.0.10", "10.96.0.11"},
				"registerWithTaints": []interface{}{
					map[string]interface{}{"effect": "", "key": "node-role.kubernetes.io/edge"},
				},
			},
		},
		{
			name: "append an element to an existing list",
			sets: []string{"clusterDNS[2]=169.254.96.16"},
			want: map[string]interface{}{
				"clusterDNS":         []interface{}{"10.96.0.10", "10.96.0.11", "169.254.96.16"},
				"registerWithTaints": []interface{}{taint},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := MergeSetsToBytes(data, tt.sets)
			if err != nil {
				t.Fatalf("MergeSetsToBytes() error = %v", err)
			}
			var got map[string]interface{}
			if err := yaml.Unmarshal(out, &got); err != nil {
				t.Fatalf("failed to unmarshal the result: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("MergeSetsToBytes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMergeSetsToBytesEmptyData(t *testing.T) {
	out, err := MergeSetsToBytes(nil, []string{"a.b=c"})
	if err != nil {
		t.Fatalf("MergeSetsToBytes() error = %v", err)
	}
	var got map[string]interface{}
	if err := yaml.Unmarshal(out, &got); err != nil {
		t.Fatalf("failed to unmarshal the result: %v", err)
	}
	want := map[string]interface{}{"a": map[string]interface{}{"b": "c"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MergeSetsToBytes() = %v, want %v", got, want)
	}
}

func TestMergeSetsToBytesReplacesValuesOfAnotherType(t *testing.T) {
	tests := []struct {
		name string
		data string
		sets []string
		want map[string]interface{}
	}{
		{
			name: "map key under a null value",
			data: "a:\n",
			sets: []string{"a.b=v"},
			want: map[string]interface{}{"a": map[string]interface{}{"b": "v"}},
		},
		{
			name: "map key under a string",
			data: "a: x\n",
			sets: []string{"a.b=v"},
			want: map[string]interface{}{"a": map[string]interface{}{"b": "v"}},
		},
		{
			name: "map key under a list",
			data: "a:\n- p\n- q\n",
			sets: []string{"a.b=v"},
			want: map[string]interface{}{"a": map[string]interface{}{"b": "v"}},
		},
		{
			name: "nested map key under a string",
			data: "a:\n  b: x\n  c: w\n",
			sets: []string{"a.b.d=v"},
			want: map[string]interface{}{"a": map[string]interface{}{"b": map[string]interface{}{"d": "v"}, "c": "w"}},
		},
		{
			name: "list index under a null value",
			data: "a:\n",
			sets: []string{"a[0]=v"},
			want: map[string]interface{}{"a": []interface{}{"v"}},
		},
		{
			name: "list index under a map",
			data: "a:\n  c: w\n",
			sets: []string{"a[0]=v"},
			want: map[string]interface{}{"a": []interface{}{"v"}},
		},
		{
			name: "nested list index under a string element",
			data: "a:\n- p\n- q\n",
			sets: []string{"a[0][0]=v"},
			want: map[string]interface{}{"a": []interface{}{[]interface{}{"v"}, "q"}},
		},
		{
			name: "map key under a map in a list element",
			data: "a:\n- b: x\n  c: w\n",
			sets: []string{"a[0].b.d=v"},
			want: map[string]interface{}{"a": []interface{}{map[string]interface{}{"b": map[string]interface{}{"d": "v"}, "c": "w"}}},
		},
		{
			name: "list index under a string in a nested list",
			data: "a:\n- - p\n  - q\n",
			sets: []string{"a[0][1][0]=v"},
			want: map[string]interface{}{"a": []interface{}{[]interface{}{"p", []interface{}{"v"}}}},
		},
		{
			name: "map key of a list element that is a string",
			data: "a:\n- p\n- q\n",
			sets: []string{"a[1].b=v"},
			want: map[string]interface{}{"a": []interface{}{"p", map[string]interface{}{"b": "v"}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := MergeSetsToBytes([]byte(tt.data), tt.sets)
			if err != nil {
				t.Fatalf("MergeSetsToBytes() error = %v", err)
			}
			var got map[string]interface{}
			if err := yaml.Unmarshal(out, &got); err != nil {
				t.Fatalf("failed to unmarshal the result: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("MergeSetsToBytes() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestMergeSetsToBytesFallsBackToThePreviousMerge(t *testing.T) {
	tests := []struct {
		name string
		data string
		sets []string
		want map[string]interface{}
	}{
		{
			name: "map key and then the same key in one set",
			data: "a: p\n",
			sets: []string{"a.b=v,a=x"},
			want: map[string]interface{}{"a": "x"},
		},
		{
			name: "list index and then the same key in one set",
			data: "a: p\n",
			sets: []string{"a[0]=v,a=x"},
			want: map[string]interface{}{"a": "x"},
		},
		{
			name: "a later set that cannot be parsed keeps the elements of an earlier set",
			data: "b: s\n",
			sets: []string{"a[0]=p", "b.c=v,b=x,a[1]=q"},
			want: map[string]interface{}{"a": []interface{}{"p", "q"}, "b": "x"},
		},
		{
			name: "a set with an empty key after a set that fills the map",
			data: "a:\n  b: w\n",
			sets: []string{"a.c=v", "a.=x"},
			want: map[string]interface{}{"a": map[string]interface{}{"b": "w", "c": "v"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := MergeSetsToBytes([]byte(tt.data), tt.sets)
			if err != nil {
				t.Fatalf("MergeSetsToBytes() error = %v", err)
			}
			var got map[string]interface{}
			if err := yaml.Unmarshal(out, &got); err != nil {
				t.Fatalf("failed to unmarshal the result: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("MergeSetsToBytes() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
