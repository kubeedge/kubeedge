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

package util

import (
	"fmt"
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
)

func TestParseSetByComma(t *testing.T) {
	testCases := []struct {
		set        string
		expectVals []string
	}{
		// Test case 1: Normal input
		{
			set:        "value1,value2,value3",
			expectVals: []string{"value1", "value2", "value3"},
		},
		// Test case 2: Input with spaces
		{
			set:        "value1=1, value2[1].var=2 , value3.var=helo",
			expectVals: []string{"value1=1", "value2[1].var=2", "value3.var=helo"},
		},
		// Test case 3: Input with quotes
		{
			set:        `"value1","value2","value3"`,
			expectVals: []string{`"value1"`, `"value2"`, `"value3"`},
		},
		// Test case 4: Input with braces
		{
			set:        "{value1},{value2},{value3}",
			expectVals: []string{"{value1}", "{value2}", "{value3}"},
		},
		// Test case 5: Mixed input
		{
			set:        `value1,{"value2","value3"},value4`,
			expectVals: []string{"value1", `{"value2","value3"}`, "value4"},
		},
		// Test case 6: Set with empty values
		{
			set:        ",value1,,value2,",
			expectVals: []string{"value1", "value2"},
		},
	}

	for _, tc := range testCases {
		got := parseSetByComma(tc.set)
		if !reflect.DeepEqual(got, tc.expectVals) {
			t.Errorf("ParseSetByComma(%q) = %v, expect %v", tc.set, got, tc.expectVals)
		}
	}
}
func TestParseSetByEqual(t *testing.T) {
	testCases := []struct {
		set         []string
		expectNames []string
		expectVals  []string
		err         string
	}{
		{
			set:         []string{"name1=value1", "name2=value2", "name3=value3"},
			expectNames: []string{"name1", "name2", "name3"},
			expectVals:  []string{"value1", "value2", "value3"},
		},
		{
			set: []string{"name1=value1", "name2value2", "name3=value3"},
			err: "item 2 has no equals sign, a value with a comma must be in double quotes",
		},
		{
			set:         []string{"name1=dmFsdWU=", "name2=dmFsdQ==", "name3={a=b,c=d}"},
			expectNames: []string{"name1", "name2", "name3"},
			expectVals:  []string{"dmFsdWU=", "dmFsdQ==", "{a=b,c=d}"},
		},
	}
	for _, tc := range testCases {
		names, vals, err := parseSetByEqual(tc.set)
		if tc.err != "" {
			assert.EqualError(t, err, tc.err)
			continue
		}
		assert.NoError(t, err)
		if !reflect.DeepEqual(names, tc.expectNames) || !reflect.DeepEqual(vals, tc.expectVals) {
			t.Errorf("Failed for input %v. Expected (%v,%v),got(%v,%v)", tc.set, tc.expectNames, tc.expectVals, names, vals)
		}
	}
}

func TestParseSetValue(t *testing.T) {
	testCases := []struct {
		vals        []string
		expectParse []interface{}
	}{
		// Test case 1: Normal input
		{
			vals:        []string{"123", "true", "3.14", "hello"},
			expectParse: []interface{}{123, true, 3.14, "hello"},
		},
		// Test case 2: Empty input
		{
			vals:        []string{},
			expectParse: []interface{}{},
		},
		// Test case 3: Input with mixed types
		{
			vals:        []string{"123", "true", "3.14", "hello", "false", "42"},
			expectParse: []interface{}{123, true, 3.14, "hello", false, 42},
		},
	}

	for _, tc := range testCases {
		got := parseSetValue(tc.vals)
		if !reflect.DeepEqual(got, tc.expectParse) {
			t.Errorf("ParseSetValue(%q) = %v, want %v", tc.vals, got, tc.expectParse)
		}
	}
}
func TestParseValue(t *testing.T) {
	testCases := []struct {
		s            string
		expectResult interface{}
	}{
		// Test case 1: Integer input
		{
			s:            "123",
			expectResult: 123,
		},
		// Test case 2: Float input
		{
			s:            "3.14",
			expectResult: 3.14,
		},
		// Test case 3: String input
		{
			s:            "hello",
			expectResult: "hello",
		},
		// Test case 4: Array input
		{
			s:            "{1, 2, 3}",
			expectResult: []int{1, 2, 3},
		},
		// Test case 5: Empty input
		{
			s:            "",
			expectResult: "",
		},
		// Test case 6: Bool true input
		{
			s:            "true",
			expectResult: true,
		},
		// Test case 7: Bool false input
		{
			s:            "false",
			expectResult: false,
		},
		// Test case 8: JSON input
		{
			s:            `{"key":"value"}`,
			expectResult: map[string]string{"key": "value"},
		},
		// Test case 9: Array input with a colon in some items
		{
			s:            "{url=http://x,b=c}",
			expectResult: []string{"url=http://x", "b=c"},
		},
		// Test case 10: Separators in and after quotation marks
		{
			s:            `{"a:b": "c:d,e", f:g:h, i :"j"}`,
			expectResult: map[string]string{"a:b": "c:d,e", "f": "g:h", "i": "j"},
		},
		{
			s:            `{"https://a","https://b"}`,
			expectResult: []string{"https://a", "https://b"},
		},
		// Test case 11: Values of different types
		{
			s:            `{"a":1,"b":"c"}`,
			expectResult: map[string]interface{}{"a": 1, "b": "c"},
		},
	}

	for _, tc := range testCases {
		result := parseValue(tc.s)
		if !reflect.DeepEqual(result, tc.expectResult) {
			t.Errorf("Failed for input %s. Expected %v, got %v", tc.s, tc.expectResult, result)
		}
	}
}

func TestParseArray(t *testing.T) {
	testCases := []struct {
		s            string
		expectResult interface{}
	}{
		// Test case 1: Integer array input
		{
			s:            "{1, 2, 3}",
			expectResult: []int{1, 2, 3},
		},
		// Test case 2: Float array input
		{
			s:            "{3.14, 2.718, 1.618}",
			expectResult: []float64{3.14, 2.718, 1.618},
		},
		// Test case 3: String array input
		{
			s:            `{"apple", "banana", "cherry"}`,
			expectResult: []string{"apple", "banana", "cherry"},
		},
		// Test case 4: String array input without quotation marks
		{
			s:            `{apple, banana, cherry}`,
			expectResult: []string{"apple", "banana", "cherry"},
		},
		// Test case 5: String number array input
		{
			s:            `{"1", "2", "3"}`,
			expectResult: []string{"1", "2", "3"},
		},
		// Test case 6: The first item does not decide the type
		{
			s:            `{1, a}`,
			expectResult: []string{"1", "a"},
		},
		{
			s:            `{ 1, 2}`,
			expectResult: []string{"1", "2"},
		},
		{
			s:            `{1, 2.5}`,
			expectResult: []float64{1, 2.5},
		},
		{
			s:            `{2.5, a}`,
			expectResult: []string{"2.5", "a"},
		},
		// Test case 7: Separators in quotation marks
		{
			s:            `{"a,b", "https://c",d"e,f"g,}`,
			expectResult: []string{"a,b", "https://c", `d"e`, `f"g`, ""},
		},
	}

	for _, tc := range testCases {
		got := parseArray(tc.s)
		if !reflect.DeepEqual(got, tc.expectResult) {
			t.Errorf("ParseArray(%q) = %v, want %v", tc.s, got, tc.expectResult)
		}
	}
}
func TestParseType(t *testing.T) {
	testCases := []struct {
		s            string
		expectResult string
	}{
		{
			s:            "123",
			expectResult: "int",
		},
		{
			s:            "3.14",
			expectResult: "float",
		},
		{
			s:            "hello",
			expectResult: "string",
		},
		{
			s:            "true",
			expectResult: "bool",
		},
		{
			s:            "false",
			expectResult: "bool",
		},
	}
	for _, tc := range testCases {
		result := parseType(tc.s)
		if result != tc.expectResult {
			t.Errorf("Failed for input %s. Expected %s,got %s", tc.s, tc.expectResult, result)
		}
	}
}

func TestGetNameFormStatus(t *testing.T) {
	testCases := []struct {
		s            string
		expectResult int
	}{
		// Test case 1: String without brackets
		{
			s:            "name1",
			expectResult: 0,
		},
		// Test case 2
		{
			s:            "name1[0].variable1",
			expectResult: 1,
		},
		// Test case 3
		{
			s:            "name1[0]",
			expectResult: 2,
		},
		// Test case 4
		{
			s:            "name1[0].variable1.value2",
			expectResult: 1,
		},
	}

	for _, tc := range testCases {
		got := getNameFormStatus(tc.s)
		if got != tc.expectResult {
			t.Errorf("GetNameFormStatus(%q) = %d, want %d", tc.s, got, tc.expectResult)
		}
	}
}

func TestSetCommonValue(t *testing.T) {
	type Config struct {
		Name  string
		Value int
	}
	testStruct := Config{Name: "initial", Value: 42}

	err := setCommonValue(&testStruct, "Name", "updated")
	if err != nil {
		t.Errorf("Failed to set value:%v", err)
	}
	if testStruct.Name != "updated" {
		t.Errorf("Failed to set string value.Expected 'updated',got '%s'", testStruct.Name)
	}

	err = setCommonValue(&testStruct, "Value", 100)
	if err != nil {
		t.Errorf("Failed to set value: %v", err)
	}
	if testStruct.Value != 100 {
		t.Errorf("Failed to set int value. Expected 100, got %d", testStruct.Value)
	}

	err = setCommonValue(&testStruct, "Name", 123)
	if err == nil {
		t.Error("Expected an error for setting incorrect value type, but got nil")
	}

	err = setCommonValue(&testStruct, "NonExistentField", "value")
	if err == nil {
		t.Error("Expected an error for setting value to non-existent field, but got nil")
	}
}
func TestParseAndSetArrayValue(t *testing.T) {
	type config struct {
		ArrayField [3]string
	}
	testStruct := config{ArrayField: [3]string{"1", "2", "3"}}
	newVal := "10"
	err := parseAndSetArrayValue(&testStruct, "ArrayField[1]", newVal)
	if err != nil {
		t.Errorf("Failed to set array value: %v", err)
	}
	expectedArray := [3]string{"1", "10", "3"}
	if !reflect.DeepEqual(testStruct.ArrayField, expectedArray) {
		t.Errorf("Failed to set array value. Expected %v, got %v", expectedArray, testStruct.ArrayField)
	}
	err = parseAndSetArrayValue(&testStruct, "ArrayField[10]", "10")
	if err == nil {
		t.Error("Expected an error for setting value to non-existent index, but got nil")
	}
}

func TestSetArrayValue(t *testing.T) {
	type Config struct {
		ArrayField [3]string
		SliceField []string
	}
	// Initialize a test struct
	testStruct := Config{
		ArrayField: [3]string{"1", "2", "3"},
		SliceField: []string{"1", "2", "3"},
	}

	// Test case 1: Set array value
	err := setArrayValue(&testStruct, "ArrayField", 1, "10")
	if err != nil {
		t.Errorf("Failed to set array value: %v", err)
	}
	expectedArray := [3]string{"1", "10", "3"}
	if !reflect.DeepEqual(testStruct.ArrayField, expectedArray) {
		t.Errorf("Failed to set array value. Expected %v, got %v", expectedArray, testStruct.ArrayField)
	}

	// Test case 2: Set value to non-existent index
	err = setArrayValue(&testStruct, "ArrayField", 10, "5")
	if err == nil {
		t.Error("Expected an error for setting value to non-existent index, but got nil")
	}

	// Test case 3: Set value with incorrect type
	err = setArrayValue(&testStruct, "ArrayField", 1, 1)
	if err == nil {
		t.Error("Expected an error for setting incorrect value type, but got nil")
	}

	// Test case 4: Set slice value
	err = setArrayValue(&testStruct, "SliceField", 1, "10")
	if err != nil {
		t.Errorf("Failed to set slice value: %v", err)
	}
	if testStruct.SliceField[1] != "10" {
		t.Errorf("Failed to set slice value. Expected '10', got '%s'", testStruct.SliceField[1])
	}

	// Test case 5: Extend slice value
	err = setArrayValue(&testStruct, "SliceField", 4, "10")
	if err != nil {
		t.Errorf("Failed to Extend slice value: %v", err)
	}
	if len(testStruct.SliceField) != 5 || testStruct.SliceField[4] != "10" {
		t.Errorf("Failed to Extend slice value. Expected '10', got '%s'", testStruct.SliceField[1])
	}
}

func TestParseFieldPath1(t *testing.T) {
	testCases := []struct {
		fieldPath     string
		expectedPath  string
		expectedIndex int
		expectedError string
	}{
		// Test case 1: Valid field path with index
		{
			fieldPath:     "ArrayField[1]",
			expectedPath:  "ArrayField",
			expectedIndex: 1,
			expectedError: "",
		},
		// Test case 2: Invalid field path (no index)
		{
			fieldPath:     "ArrayField",
			expectedPath:  "",
			expectedIndex: -1,
			expectedError: "invalid field path",
		},
	}

	for _, tc := range testCases {
		path, index, err := parseFieldPath1(tc.fieldPath)
		// Check if the output matches the expected output
		if path != tc.expectedPath || index != tc.expectedIndex || fmt.Sprintf("%v", err) != tc.expectedError {
			t.Errorf("Failed for field path %s. Expected (%s, %d, %s), got (%s, %d, %v)", tc.fieldPath, tc.expectedPath, tc.expectedIndex, tc.expectedError, path, index, err)
		}
	}
}

type Config struct {
	Name1 Name1Config
}

type Name1Config struct {
	Name2 []Name2Config
}

type Name2Config struct {
	Variable1 int
	Variable2 float64
	Variable3 string
}

func TestSetVariableValue(t *testing.T) {
	config := &Config{
		Name1: Name1Config{
			Name2: []Name2Config{
				{Variable1: 10, Variable2: 3.14, Variable3: "hello"},
				{Variable1: 20, Variable2: 6.28, Variable3: "world"},
			},
		},
	}

	err := setVariableValue(config, "Name1.Name2[0].Variable1", 100)
	if err != nil {
		t.Errorf("Error updating field: %v", err)
	}
	if config.Name1.Name2[0].Variable1 != 100 {
		t.Errorf("Variable1 not updated properly")
	}

	err = setVariableValue(config, "Name1.Name2[1].Variable4", "new value")
	if err == nil {
		t.Error("Expected error for updating non-existent field, but got nil")
	}

	err = setVariableValue(config, "Name1.Name2[2].Variable1", 200)
	if err != nil {
		t.Errorf("Error updating field: %v", err)
	}
	if config.Name1.Name2[2].Variable1 != 200 {
		t.Errorf("Variable1 not updated properly")
	}
}

func TestSetVariableValue_TypeMismatch(t *testing.T) {
	config := &Config{
		Name1: Name1Config{
			Name2: []Name2Config{
				{Variable1: 10, Variable2: 3.14, Variable3: "hello"},
				{Variable1: 20, Variable2: 6.28, Variable3: "world"},
			},
		},
	}

	err := setVariableValue(config, "Name1.Name2[0].Variable1", "string value")
	if err == nil {
		t.Error("Expected error for type mismatch, but got nil")
	}
}

func TestSetVariableValue_EmptySlice(t *testing.T) {
	config := &Config{
		Name1: Name1Config{},
	}

	err := setVariableValue(config, "Name1.Name2[0].Variable1", 100)
	if err != nil {
		t.Errorf("Error updating field: %v", err)
	}
	if config.Name1.Name2[0].Variable1 != 100 {
		t.Errorf("Variable1 not updated properly")
	}
}

func TestEdgeCoreConfig(t *testing.T) {
	cfg := v1alpha2.NewDefaultEdgeCoreConfig()
	if err := ParseSet(cfg, `database.AliasName=test,database.driverName=mysql,modules.dbTest.enable=true,Modules.Edged.TailoredKubeletFlag.HostnameOverride=hy,Modules.MetaManager.MetaServer.ServiceAccountIssuers={ht,jl},featureGates={"alpha":true,"ht":false}`); err != nil {
		t.Fatal(err)
	}
	t.Log(cfg.DataBase.AliasName, cfg.DataBase.DriverName, cfg.Modules.DBTest.Enable, cfg.Modules.Edged.TailoredKubeletFlag.HostnameOverride, cfg.Modules.MetaManager.MetaServer.ServiceAccountIssuers, cfg.FeatureGates)
}

func TestSetEdgeCoreConfigRegisterWithTaints(t *testing.T) {
	cfg := v1alpha2.NewDefaultEdgeCoreConfig()
	if err := ParseSet(cfg, `Modules.Edged.TailoredKubeletConfig.RegisterWithTaints[0]={"key":"node-role.kubernetes.io/edge","value":"","effect":"NoSchedule"}`); err != nil {
		t.Fatal(err)
	}
	if err := ParseSet(cfg, `Modules.Edged.TailoredKubeletConfig.RegisterWithTaints[1].Key=node-role.kubernetes.io/edge,Modules.Edged.TailoredKubeletConfig.RegisterWithTaints[1].Value=edge-node-01,Modules.Edged.TailoredKubeletConfig.RegisterWithTaints[1].Effect=NoExecute`); err != nil {
		t.Fatal(err)
	}
	t.Log(cfg.Modules.Edged.TailoredKubeletConfig.RegisterWithTaints)
}

func TestSetEdgeCoreConfigWithPtrValue(t *testing.T) {
	cfg := v1alpha2.NewDefaultEdgeCoreConfig()
	// ImageGCHighThresholdPercent *int32
	// RegisterNode *bool
	// ReportEvent bool
	if err := ParseSet(cfg, `Modules.Edged.TailoredKubeletConfig.ImageGCHighThresholdPercent=90,Modules.Edged.TailoredKubeletConfig.RegisterNode=true,Modules.Edged.ReportEvent=true`); err != nil {
		t.Fatal(err)
	}
	t.Log(*cfg.Modules.Edged.TailoredKubeletConfig.ImageGCHighThresholdPercent, *cfg.Modules.Edged.TailoredKubeletConfig.RegisterNode, cfg.Modules.Edged.ReportEvent)
}

func TestSetEdgeCoreConfigWithMultiIntValue(t *testing.T) {
	cfg := v1alpha2.NewDefaultEdgeCoreConfig()
	// MaxPods int32
	// MaxOpenFiles int64
	// ServiceBus.Port int
	// MqttQOS uint8
	if err := ParseSet(cfg, `Modules.Edged.TailoredKubeletConfig.MaxPods=111,Modules.Edged.TailoredKubeletConfig.MaxOpenFiles=1000001,Modules.ServiceBus.Port=9061,Modules.EventBus.MqttQOS=1`); err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, int32(111), cfg.Modules.Edged.TailoredKubeletConfig.MaxPods)
	assert.Equal(t, int64(1000001), cfg.Modules.Edged.TailoredKubeletConfig.MaxOpenFiles)
	assert.Equal(t, int(9061), cfg.Modules.ServiceBus.Port)
	assert.Equal(t, uint8(1), cfg.Modules.EventBus.MqttQOS)
}

func TestParseSetPassword(t *testing.T) {
	const (
		field    = "modules.eventBus.mqttPassword="
		noField  = "item 2 does not start with a field of the config, a value with a comma must be in double quotes"
		noEquals = "item 2 has no equals sign, a value with a comma must be in double quotes"
		hidden   = "modules.eventBus.mqttPassword: a double quote or brace inside the value takes in the text after it"
	)
	cases := []struct {
		name    string
		set     string
		want    string
		wantErr string
	}{
		{"one equals sign", field + "czNjcjN0MTI=,modules.edgeHub.heartbeat=7", "czNjcjN0MTI=", ""},
		{"two equals signs", field + "czNjcjN0MQ==,modules.edgeHub.heartbeat=7", "czNjcjN0MQ==", ""},
		{"quoted field syntax", field + `"abc,def=ghi",modules.edgeHub.heartbeat=7`, "abc,def=ghi", ""},
		{"unclosed quote in the last field", "modules.edgeHub.heartbeat=7," + field + `a"b`, `a"b`, ""},
		{"unclosed brace in the last field", "modules.edgeHub.heartbeat=7," + field + `{ab`, `{ab`, ""},
		{"only a double quote", "modules.edgeHub.heartbeat=7," + field + `"`, `"`, ""},
		{"only a single quote", field + `',modules.edgeHub.heartbeat=7`, `'`, ""},
		{"comma", field + `s3c,r3t,modules.edgeHub.heartbeat=7`, "", noEquals},
		{"comma in single quotes", field + `'s3c,r3t',modules.edgeHub.heartbeat=7`, "", noEquals},
		{"equals sign after the comma", field + `abc,s3cr3t=x,modules.edgeHub.heartbeat=7`, "", noField},
		{"equals sign after the comma, upper case", field + `abc,S3cr3t.a=x,modules.edgeHub.heartbeat=7`, "", noField},
		{"equals sign and quote after the comma", field + `abc,s3cr3t="x,y=z"w`, "", noField},
		{"unclosed quote", field + `s3cr3t"b,modules.edgeHub.heartbeat=7`, "", hidden},
		{"quotes in two fields", field + `s3cr3t"b,modules.eventBus.mqttUsername=c"d`, "", hidden},
		{"unclosed brace", field + `s3cr3t{b,modules.edgeHub.heartbeat=7`, "", hidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := v1alpha2.NewDefaultEdgeCoreConfig()
			err := ParseSet(cfg, c.set)
			if c.wantErr != "" {
				assert.EqualError(t, err, c.wantErr)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, c.want, cfg.Modules.EventBus.MqttPassword)
			assert.EqualValues(t, 7, cfg.Modules.EdgeHub.Heartbeat)
		})
	}
}

func TestParseArrayQuoteItem(t *testing.T) {
	assert.Equal(t, []string{`"`}, parseValue(`{"}`))
}

func TestConvertTargetValueNumbers(t *testing.T) {
	int32Value := int32(7)
	cases := []struct {
		value interface{}
		want  interface{} // or the zero value of the type that cannot hold the value
		ok    bool
	}{
		{255, uint8(255), true},
		{300, uint8(0), false},
		{-1, uint8(0), false},
		{-1, uint64(0), false},
		{5000000000, int32(0), false},
		{7.0, int32(7), true},
		{7.5, int32(0), false},
		{1e30, int64(0), false},
		{math.Exp2(63), int64(0), false},
		{math.NaN(), int64(0), false},
		{0.1, float32(0.1), true},
		{1e300, float32(0), false},
		{7, 7.0, true},
		{7, &int32Value, true},
		{7.5, new(int32), false},
		{65, new(string), false},
	}
	for _, c := range cases {
		targetType := reflect.TypeOf(c.want)
		t.Run(fmt.Sprintf("%v to %s", c.value, targetType), func(t *testing.T) {
			got, err := convertTargetValue(targetType, reflect.ValueOf(c.value))
			if !c.ok {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, c.want, got.Interface())
		})
	}
}

func TestParseSetRefusesLossyValue(t *testing.T) {
	const convert = ": Convert to target value failed, err: "
	for _, c := range []struct{ set, want string }{
		{"modules.eventBus.mqttQOS=300",
			"Modules.EventBus.MqttQOS" + convert + "The number does not fit type uint8"},
		{"modules.edged.tailoredKubeletConfig.syncFrequency=s3cr3t",
			"Modules.Edged.TailoredKubeletConfig.SyncFrequency" + convert +
				"The value does not fit type v1.Duration, or has a field that it lacks"},
		{`Modules.Edged.TailoredKubeletConfig.RegisterWithTaints[0]={"key":"k","unknown":"s3cr3t"}`,
			"Modules.Edged.TailoredKubeletConfig.RegisterWithTaints" +
				": Convert to elem value failed, err: The value does not fit type v1.Taint, or has a field that it lacks"},
		{`modules.edged.tailoredKubeletConfig.evictionHard={"k":"s3cr3t","j":5}`,
			"Modules.Edged.TailoredKubeletConfig.EvictionHard" + convert +
				"The value does not fit type map[string]string, or has a field that it lacks"},
		{`modules.eventBus.mqttPassword={{s3cr3t}:b}`,
			"Modules.EventBus.MqttPassword" + convert +
				"Provided value type map[string]string does not match target type string"},
		{`modules.metaManager.metaServer={"dummyServer":"s3cr3t"}`,
			"Modules.MetaManager.MetaServer" + convert +
				"Provided value type map[string]string does not match target type *v1alpha2.MetaServer"},
	} {
		err := ParseSet(v1alpha2.NewDefaultEdgeCoreConfig(), c.set)
		assert.EqualError(t, err, c.want, c.set)
	}
}
