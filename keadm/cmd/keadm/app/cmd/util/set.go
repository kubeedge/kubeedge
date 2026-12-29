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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/kubeedge/kubeedge/pkg/util/keadmset"
)

// ParseSetByCommma splits a set line according to the comma.
//
// A set line is of the form "hello, world" or {a, b, c}
func parseSetByComma(set string) []string {
	var vals []string
	var buffer strings.Builder
	var inQuotes, inBraces bool

	for _, char := range set {
		switch {
		case char == ',' && !inBraces && !inQuotes:
			val := buffer.String()
			if val != "" {
				vals = append(vals, val)
			}
			buffer.Reset()
		case char == '{' && !inQuotes:
			inBraces = true
			buffer.WriteRune(char)
		case char == '}' && !inQuotes:
			inBraces = false
			buffer.WriteRune(char)
		case char == '"':
			inQuotes = !inQuotes
			buffer.WriteRune(char)
		case !unicode.IsSpace(char) || inQuotes || inBraces:
			buffer.WriteRune(char)
		}
	}
	if buffer.Len() > 0 {
		vals = append(vals, buffer.String())
	}

	return vals
}

// ParseSetByEqual splits a set line according to the first equal: a value can have more.
//
// A set line is of the form ["name1=value1","name2=value2"]
func parseSetByEqual(set []string) ([]string, []string, error) {
	var names []string
	var vals []string
	for i, s := range set {
		name, val, found := strings.Cut(s, "=")
		if !found {
			// Without the item: it can be a part of a password.
			return nil, nil, fmt.Errorf("item %d has no equals sign, a value with a comma must be in double quotes", i+1)
		}
		names = append(names, name)
		vals = append(vals, val)
	}
	return names, vals, nil
}

// ParseSetValue parses the value in the split set line.
// The type of value must be interpreted by int, float64, string and array.
func parseSetValue(vals []string) []interface{} {
	parsedvals := make([]interface{}, len(vals))
	for i, s := range vals {
		parsedvals[i] = parseValue(s)
	}
	return parsedvals
}

// ParseValue parses the value and interprets it to int, float64, string and array.
// The representation of {value} will be interpreted by array.
func parseValue(s string) interface{} {
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		if pairs := splitItems(s[1:len(s)-1], pairPattern); pairs != nil {
			return parseMap(pairs)
		}
		return parseArray(s)
	}

	if intValue, err := strconv.Atoi(s); err == nil {
		return intValue
	}
	if floatValue, err := strconv.ParseFloat(s, 64); err == nil {
		return floatValue
	}
	if boolvalue, err := strconv.ParseBool(s); err == nil {
		return boolvalue
	}
	return trimStringVal(s)
}

// The first item or key:value pair in the braces and the separator after it. A comma or colon
// in a double-quoted item, key or value belongs to it.
var (
	itemPattern = regexp.MustCompile(`^(\s*"[^"]*"\s*|[^,]*)(,|$)`)
	pairPattern = regexp.MustCompile(`^(\s*"[^"]*"\s*|[^,:"]*):(\s*"[^"]*"\s*|[^,]*)(,|$)`)
)

// splitItems returns the submatches of each item in s, or nil if one does not match.
func splitItems(s string, pattern *regexp.Regexp) [][]string {
	var items [][]string
	for {
		item := pattern.FindStringSubmatch(s)
		if item == nil {
			return nil
		}
		items = append(items, item)
		if item[len(item)-1] == "" {
			return items
		}
		s = s[len(item[0]):]
	}
}

// ParseMap parses the key:value pairs of a map, matched by pairPattern.
func parseMap(pairs [][]string) interface{} {
	keys, vals := make([]string, len(pairs)), make([]string, len(pairs))
	for i, pair := range pairs {
		keys[i], vals[i] = pair[1], pair[2]
	}
	parsedKeys, parsedVals := parseSetValue(keys), parseSetValue(vals)
	for i, key := range parsedKeys {
		// A key in braces is parsed to a list, which can't be a map key.
		if !reflect.TypeOf(key).Comparable() {
			parsedKeys[i] = trimStringVal(keys[i])
		}
	}
	myMap := makeMap(commonType(parsedKeys), commonType(parsedVals))
	for i, key := range parsedKeys {
		setValue(myMap, key, parsedVals[i])
	}
	return myMap
}

// commonType returns the type of the values, or of interface{} if they differ in type.
func commonType(vals []interface{}) reflect.Type {
	valType := reflect.TypeOf(vals[0])
	for _, val := range vals {
		if reflect.TypeOf(val) != valType {
			return reflect.TypeFor[interface{}]()
		}
	}
	return valType
}

// use reflect build map
func makeMap(keyType, valueType reflect.Type) interface{} {
	mapType := reflect.MapOf(keyType, valueType)
	return reflect.MakeMap(mapType).Interface()
}

// append <k,v> into map
func setValue(m interface{}, key interface{}, value interface{}) {
	v := reflect.ValueOf(m)
	k := reflect.ValueOf(key)
	vv := reflect.ValueOf(value)
	v.SetMapIndex(k, vv)
}

// ParseArray parses the value of array. It is of numbers only if all its items are.
func parseArray(s string) interface{} {
	items := splitItems(s[1:len(s)-1], itemPattern)
	vals := make([]string, len(items))
	for i, item := range items {
		vals[i] = item[1]
	}
	// A space before the first number makes it a list of strings.
	if firstType := parseType(vals[0]); firstType == "int" || firstType == "float" {
		if ints, ok := parseItems(vals, strconv.Atoi); ok {
			return ints
		}
		if floats, ok := parseItems(vals, parseFloat); ok {
			return floats
		}
	}
	for i, val := range vals {
		vals[i] = trimStringVal(val)
	}
	return vals
}

func parseFloat(s string) (float64, error) {
	return strconv.ParseFloat(s, 64)
}

// parseItems parses all the items, or returns false.
func parseItems[T any](vals []string, parse func(string) (T, error)) ([]T, bool) {
	items := make([]T, len(vals))
	for i, val := range vals {
		item, err := parse(strings.TrimSpace(val))
		if err != nil {
			return nil, false
		}
		items[i] = item
	}
	return items, true
}

func trimStringVal(s string) string {
	// trim space
	s = strings.TrimSpace(s)
	if len(s) > 1 && ((strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'")) || (strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\""))) {
		// trim paired single or double quotation marks
		s = s[1 : len(s)-1]
	}
	return s
}

// ParseType parses the type of array and interprets it to int, float64, string.
func parseType(s string) string {
	// Check if it's an integer
	if _, err := strconv.Atoi(s); err == nil {
		return "int"
	}
	// Check if it's a float
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return "float"
	}
	// Check if it's a bool
	if _, err := strconv.ParseBool(s); err == nil {
		return "bool"
	}
	// Otherwise, it's a string
	return "string"
}

// GetNameFormStatus judges the types of names.
// The name has three forms:
//
//	1)name1 = value1, return 0
//	2)name1[0].variable1 = value1, return 1
//	3)name1[0] = value1, return 2
func getNameFormStatus(s string) int {
	if !strings.Contains(s, "[") && !strings.Contains(s, "]") {
		return 0
	}
	closeBracketIndex := strings.Index(s, "]")
	if closeBracketIndex != (len(s) - 1) {
		return 1
	}
	if closeBracketIndex == (len(s) - 1) {
		return 2
	}
	return -1
}

func isNumericKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// SetCommonValue modifies the new value of the name in the config represented by struct.
// The type of new value may be int, float, string, splic.
// The name is represented by name1.name2.(...).nameM.
func setCommonValue(structPtr interface{}, fieldPath string, value interface{}) error {
	structVal := reflect.ValueOf(structPtr).Elem()

	path := strings.Split(fieldPath, ".")
	var fieldVal reflect.Value
	fieldVal = structVal
	for _, p := range path {
		fieldVal = getFieldValue(fieldVal, p)
		if !fieldVal.IsValid() {
			return fmt.Errorf("%s: No such field: %s in Config", fieldPath, p)
		}
	}

	// Set new value
	val := reflect.ValueOf(value)
	convertedValue, err := convertTargetValue(fieldVal.Type(), val)
	if err != nil {
		return fmt.Errorf("%s: Convert to target value failed, err: %s", fieldPath, err)
	}
	fieldVal.Set(convertedValue)

	return nil
}

// GetFieldValue gets the fieldname of the struct.
func getFieldValue(v reflect.Value, fieldName string) reflect.Value {
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
	}

	f := v.FieldByName(fieldName)
	if !f.IsValid() {
		return reflect.Value{}
	}
	return f
}

// ParseAndSetArrayValue combines the function of SetArrayValue and ParseFieldPath1.
func parseAndSetArrayValue(structPtr interface{}, fieldPath string, newValue interface{}) error {
	path, index, _ := parseFieldPath1(fieldPath)
	err := setArrayValue(structPtr, path, index, newValue)
	return err
}

// SetArrayValue modifies the new value of the name in the config represented by struct.
// The type of new value may be int, float, string.
// The name is represented by name1.name2.(...).nameM[N].
func setArrayValue(structPtr interface{}, fieldPath string, index int, newValue interface{}) error {
	v := reflect.ValueOf(structPtr).Elem()

	pathParts := strings.Split(fieldPath, ".")
	var fieldVal reflect.Value
	fieldVal = v
	for _, part := range pathParts {
		fieldVal = getFieldValue(fieldVal, part)
		if !fieldVal.IsValid() {
			return fmt.Errorf("%s: No such field: %s in Config", fieldPath, part)
		}
	}
	if fieldVal.Kind() != reflect.Array && fieldVal.Kind() != reflect.Slice && fieldVal.Kind() != reflect.Map {
		return fmt.Errorf("%s is not an array,slice and map", pathParts[len(pathParts)-1])
	}

	if fieldVal.Kind() == reflect.Array {
		// If it is an array, you need to check whether the index is within the range
		if index < 0 || index >= fieldVal.Len() {
			return fmt.Errorf("index out of range for %s", pathParts[len(pathParts)-1])
		}
	} else if fieldVal.Kind() == reflect.Slice {
		if index < 0 {
			return fmt.Errorf("index out of range for %s", pathParts[len(pathParts)-1])
		}
		// If it is a slice, you need to ensure its capacity
		ensureSliceCapacity(fieldVal, index)
	}
	// Set new value
	valueToSet := reflect.ValueOf(newValue)
	elemType := fieldVal.Type().Elem()
	convertedValue, err := convertTargetValue(elemType, valueToSet)
	if err != nil {
		return fmt.Errorf("%s: Convert to elem value failed, err: %s", fieldPath, err)
	}
	fieldVal.Index(index).Set(convertedValue)
	return nil
}

// convertTargetValue convert newValue to targetType
func convertTargetValue(targetType reflect.Type, valueToSet reflect.Value) (reflect.Value, error) {
	if valueToSet.Type().AssignableTo(targetType) {
		return valueToSet, nil
	}
	// support field convert like string to string alias(eg. v1.TaintEffect)
	// string to int or int to string is intentionally forbid to avoid ambiguity
	if targetType.Kind() == valueToSet.Kind() && valueToSet.Type().ConvertibleTo(targetType) {
		return valueToSet.Convert(targetType), nil
	}
	// support numeric convert
	if isNumericKind(targetType.Kind()) && isNumericKind(valueToSet.Kind()) {
		return convertNumber(targetType, valueToSet)
	}
	// support point value, but not a map for a section: it would reset the fields not in the map
	if targetType.Kind() == reflect.Ptr &&
		!(targetType.Elem().Kind() == reflect.Struct && valueToSet.Kind() == reflect.Map) {
		convertedValue, err := convertTargetValue(targetType.Elem(), valueToSet)
		if err != nil {
			return reflect.Value{}, err
		}
		ptr := reflect.New(targetType.Elem())
		ptr.Elem().Set(convertedValue)
		return ptr, nil
	}
	// use JSON Marshal & Unmarshal to handle map to struct & map to map conversion
	if targetType.Kind() == reflect.Struct || targetType.Kind() == reflect.Map {
		jsonNewValue, err := json.Marshal(valueToSet.Interface())
		if err != nil {
			return reflect.Value{}, err
		}
		targetValue := reflect.New(targetType).Interface()
		decoder := json.NewDecoder(bytes.NewReader(jsonNewValue))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(targetValue); err != nil {
			// Without the error of the decoder: it can contain the value.
			return reflect.Value{}, fmt.Errorf("The value does not fit type %s, or has a field that it lacks", targetType)
		}
		return reflect.Indirect(reflect.ValueOf(targetValue)), nil
	}
	return reflect.Value{}, fmt.Errorf("Provided value type %s does not match target type %s", valueToSet.Type(), targetType)
}

// convertNumber converts a number to a numeric type. It returns an error, without the number,
// if an integer type cannot hold it exactly or a float type would make it infinite.
func convertNumber(targetType reflect.Type, number reflect.Value) (reflect.Value, error) {
	converted := number.Convert(targetType)
	var fits bool
	if converted.CanFloat() {
		fits = !number.CanFloat() || !converted.OverflowFloat(number.Float())
	} else if !number.CanFloat() || !math.IsNaN(number.Float()) {
		fits = exactNumber(converted).Cmp(exactNumber(number)) == 0
	}
	if !fits {
		return reflect.Value{}, fmt.Errorf("The number does not fit type %s", targetType)
	}
	return converted, nil
}

// exactNumber returns the value of a number other than NaN, to compare numbers of any types.
func exactNumber(number reflect.Value) *big.Float {
	switch {
	case number.CanInt():
		return new(big.Float).SetInt64(number.Int())
	case number.CanUint():
		return new(big.Float).SetUint64(number.Uint())
	default:
		return new(big.Float).SetFloat64(number.Float())
	}
}

func ensureSliceCapacity(sliceVal reflect.Value, index int) {
	if index >= sliceVal.Len() {
		newSlice := reflect.MakeSlice(sliceVal.Type(), index+1, index+1)
		reflect.Copy(newSlice, sliceVal)
		sliceVal.Set(newSlice)
	}
}

// ParseFieldPath1 parses the names in form of "name1.name2.(...).nameM[N]".
// path : name1.name2.(...).nameM, index : N
func parseFieldPath1(fieldPath string) (string, int, error) {
	parts := strings.Split(fieldPath, "[")
	if len(parts) != 2 {
		return "", -1, errors.New("invalid field path")
	}

	path := parts[0]
	indexStr := strings.TrimSuffix(parts[1], "]")
	index, err := strconv.Atoi(indexStr)
	if err != nil {
		return "", -1, fmt.Errorf("invalid index: %v", err)
	}

	return path, index, errors.New("")
}

// SetVariableValue modifies the new value of the name in the config represented by struct.
// The type of new value may be int, float, string.
// The name is represented by name1.name2.(...).nameM[N].variable1.
func setVariableValue(obj interface{}, fieldPath string, value interface{}) error {
	objValue := reflect.ValueOf(obj)
	if objValue.Kind() != reflect.Ptr {
		return errors.New("obj must be a pointer")
	}
	objValue = objValue.Elem()
	fieldNames := parseFieldPath(fieldPath)

	for i, fieldName := range fieldNames[:len(fieldNames)-1] {
		switch objValue.Kind() {
		case reflect.Struct:
			objValue = objValue.FieldByName(fieldName)
		case reflect.Slice:
			index, err := getIndex(fieldName)
			if err != nil {
				return err
			}
			if index < 0 {
				return fmt.Errorf("index out of range for field %s", fieldName)
			}
			ensureSliceCapacity(objValue, index)
			objValue = objValue.Index(index)
		case reflect.Ptr:
			if objValue.IsNil() {
				objValue.Set(reflect.New(objValue.Type().Elem()))
			}
			objValue = objValue.Elem()
		default:
			return fmt.Errorf("field %s is neither a struct nor a slice nor a pointer", fieldName)
		}
		if objValue.Kind() == reflect.Ptr && objValue.Elem().Kind() == reflect.Struct {
			objValue = objValue.Elem()
		}
		if i == len(fieldNames)-2 && objValue.Kind() != reflect.Struct {
			return fmt.Errorf("field %s is not a struct", fieldNames[i])
		}
	}

	targetFieldName := fieldNames[len(fieldNames)-1]
	if objValue.Kind() == reflect.Ptr {
		if objValue.IsNil() {
			objValue.Set(reflect.New(objValue.Type().Elem()))
		}
		objValue = objValue.Elem()
	}
	targetFieldValue := objValue.FieldByName(targetFieldName)
	if !targetFieldValue.IsValid() {
		return fmt.Errorf("field %s not found", targetFieldName)
	}
	if !targetFieldValue.CanSet() {
		return fmt.Errorf("field %s cannot be set", targetFieldName)
	}

	valueToSet := reflect.ValueOf(value)
	convertedValue, err := convertTargetValue(targetFieldValue.Type(), valueToSet)
	if err != nil {
		return fmt.Errorf("%s: Convert to target value failed, err: %s", fieldPath, err)
	}

	targetFieldValue.Set(convertedValue)

	return nil
}

// Split fieldPath by "." and "[" to separate fields and indexes
func parseFieldPath(fieldPath string) []string {
	fields := strings.FieldsFunc(fieldPath, func(r rune) bool {
		return r == '.' || r == '[' || r == ']'
	})

	// Remove empty fields and trim brackets from indexes
	var cleanedFields []string
	for _, f := range fields {
		if f != "" {
			cleanedFields = append(cleanedFields, strings.Trim(f, "[]"))
		}
	}

	return cleanedFields
}

func getIndex(field string) (int, error) {
	index, err := strconv.Atoi(field)
	if err != nil {
		return -1, fmt.Errorf("invalid index: %s", field)
	}
	return index, nil
}

func findFieldByTag(obj interface{}, k int, tagName []string, fieldNames []string) {
	if k == len(tagName) {
		return
	}
	v := reflect.ValueOf(obj)
	t := v.Type()
	if v.Kind() == reflect.Ptr {
		v = v.Elem()
		t = t.Elem()
	}

	if isFirstLetterUpper(tagName[k]) {
		fieldNames[k] = tagName[k]
		findFieldByTag(v.FieldByName(tagName[k]).Interface(), k+1, tagName, fieldNames)
	}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tagValue := field.Tag.Get("json")
		if !isFirstLetterUpper(tagName[k]) && tagValue == "" && i >= t.NumField() {
			upperTagName := upperFirstLetter(tagName[k])
			fieldNames[k] = upperTagName
			findFieldByTag(v.FieldByName(upperTagName).Interface(), k+1, tagName, fieldNames)
		}
		tagVals := strings.Split(tagValue, ",")
		if tagVals[0] == tagName[k] {
			fieldNames[k] = field.Name
			findFieldByTag(v.Field(i).Interface(), k+1, tagName, fieldNames)
		}
	}
}

func upperFirstLetter(s string) string {
	if len(s) > 0 {
		firstChar := []rune(s)[0]
		upperFirstChar := unicode.ToUpper(firstChar)
		return string(upperFirstChar) + s[1:]
	}
	return ""
}

// Determine whether the first letter is capitalized
func isFirstLetterUpper(s string) bool {
	if s == "" {
		return false
	}
	r := rune(s[0])
	return unicode.IsUpper(r)
}

func parseTag(cfg interface{}, name string) string {
	names := strings.Split(name, ".")
	var parseName string
	if isFirstLetterUpper(names[0]) {
		parseName = name
	} else {
		fieldNames := make([]string, len(names))
		findFieldByTag(cfg, 0, names, fieldNames)
		for i, fieldName := range fieldNames {
			if i == len(fieldNames)-1 {
				parseName = parseName + fieldName
			} else {
				parseName = parseName + fieldName + "."
			}
		}
	}
	return parseName
}

// startsWithField returns whether the first part of the name is a field of the config.
func startsWithField(cfg interface{}, name string) bool {
	first, _, _ := strings.Cut(name, ".")
	first, _, _ = strings.Cut(first, "[")
	cfgType := reflect.TypeOf(cfg).Elem()
	if isFirstLetterUpper(first) {
		_, found := cfgType.FieldByName(first)
		return found
	}
	for i := 0; i < cfgType.NumField(); i++ {
		if tag, _, _ := strings.Cut(cfgType.Field(i).Tag.Get("json"), ","); tag != "" && tag == first {
			return true
		}
	}
	return false
}

func ParseSet(cfg interface{}, set string) error {
	sets := parseSetByComma(set)
	names, vals, err := parseSetByEqual(sets)
	if err != nil {
		return err
	}
	for i, val := range vals {
		if !startsWithField(cfg, names[i]) {
			// Without the name: it can be a part of a password.
			return fmt.Errorf("item %d does not start with a field of the config, a value with a comma must be in double quotes", i+1)
		}
		if keadmset.MayHideField(val) {
			// Without the value: it can be a password.
			return fmt.Errorf("%s: a double quote or brace inside the value takes in the text after it", names[i])
		}
	}
	parseVals := parseSetValue(vals)
	for i, name := range names {
		status := getNameFormStatus(name)
		parseTagName := parseTag(cfg, name)
		switch status {
		//name1.name2=val
		case 0:
			if err := setCommonValue(cfg, parseTagName, parseVals[i]); err != nil {
				return err
			}
		//name1.name[1].var=val
		case 1:
			if err := setVariableValue(cfg, parseTagName, parseVals[i]); err != nil {
				return err
			}
		//name[0]=val
		case 2:
			if err := parseAndSetArrayValue(cfg, parseTagName, parseVals[i]); err != nil {
				return err
			}
		default:
			return errors.New("The field is not support")
		}
	}
	return nil
}
