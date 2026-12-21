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

package iotdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/apache/iotdb-client-go/v2/client"

	"github.com/kubeedge/mapper-framework/pkg/common"
)

const (
	modelTable = "table"
	modelTree  = "tree"

	defaultUsername          = "root"
	defaultConnectionTimeout = 10000 // milliseconds
	defaultQueryTimeoutMs    = 5000  // milliseconds
	iotdbPasswordEnv         = "IOTDB_PASSWORD"
	fallbackPasswordEnv      = "PASSWORD"
)

type DataBaseConfig struct {
	IoTDBClientConfig *IoTDBClientConfig `json:"iotdbClientConfig,omitempty"`

	pool     *sessionPool
	writer   databaseWriter
	property *common.DataModel
}

type IoTDBClientConfig struct {
	Addr     string `json:"addr,omitempty"`
	Database string `json:"database,omitempty"`
	UserName string `json:"userName,omitempty"`
	Model    string `json:"model,omitempty"`
}

type databaseWriter interface {
	Write(data *common.DataModel) error
}

type iotdbValueType struct {
	clientType client.TSDataType
	sqlType    string
	encoding   string
}

// NewDataBaseClient parses and validates the IoTDB client configuration.
func NewDataBaseClient(config json.RawMessage) (*DataBaseConfig, error) {
	configData := new(IoTDBClientConfig)
	if err := json.Unmarshal(config, configData); err != nil {
		return nil, fmt.Errorf("invalid iotdb client config: %w", err)
	}
	if err := configData.normalize(); err != nil {
		return nil, err
	}
	return &DataBaseConfig{
		IoTDBClientConfig: configData,
	}, nil
}

func (c *IoTDBClientConfig) normalize() error {
	c.Addr = strings.TrimSpace(c.Addr)
	c.Database = strings.TrimSpace(c.Database)
	c.UserName = strings.TrimSpace(c.UserName)
	c.Model = strings.ToLower(strings.TrimSpace(c.Model))

	if c.Addr == "" {
		return errors.New("iotdb addr is required")
	}
	if _, _, err := splitAddr(c.Addr); err != nil {
		return err
	}
	if c.Database == "" {
		return errors.New("iotdb database is required")
	}
	if c.Model == "" {
		c.Model = modelTable
	}
	if c.Model != modelTable && c.Model != modelTree {
		return fmt.Errorf("iotdb model %q is not supported, must be table or tree", c.Model)
	}
	if c.Model == modelTree {
		c.Database = strings.TrimPrefix(c.Database, "root.")
	}
	if !isValidIdentifier(c.Database) {
		return fmt.Errorf("iotdb database %q must start with a letter or underscore and contain only letters, digits and underscores", c.Database)
	}
	if c.Model == modelTable {
		// Table model database names are case-insensitive.
		c.Database = strings.ToLower(c.Database)
	}
	if c.UserName == "" {
		c.UserName = defaultUsername
	}
	return nil
}

// InitDbClient prepares the writer for a device property. Sessions are shared
// by all device properties that use the same addr, database, user and model.
// The target table or time series is created when missing, and an existing
// one is checked against the configured data type.
func (d *DataBaseConfig) InitDbClient(data *common.DataModel, dataType string) error {
	if d == nil || d.IoTDBClientConfig == nil {
		return errors.New("iotdb client config is empty")
	}
	if data == nil {
		return errors.New("device data is nil")
	}
	if data.Namespace == "" || data.DeviceName == "" || data.PropertyName == "" {
		return errors.New("device namespace, name and property are required")
	}
	if err := d.CloseSession(); err != nil {
		return err
	}
	config := d.IoTDBClientConfig
	property := &common.DataModel{Namespace: data.Namespace, DeviceName: data.DeviceName, PropertyName: data.PropertyName}
	if config.Model == modelTable {
		if err := registerProperty(config, property.Namespace, property.DeviceName, property.PropertyName); err != nil {
			return err
		}
	}
	pool := acquirePool(config)
	var (
		writer databaseWriter
		err    error
	)
	switch config.Model {
	case modelTable:
		writer, err = newTableWriter(pool, config.Database, property, dataType)
	case modelTree:
		writer, err = newTreeWriter(pool, config.Database, property, dataType)
	default:
		err = fmt.Errorf("iotdb model %q is not supported", config.Model)
	}
	if err != nil {
		_ = pool.release()
		if config.Model == modelTable {
			unregisterProperty(config, property.Namespace, property.DeviceName, property.PropertyName)
		}
		return err
	}
	d.pool = pool
	d.writer = writer
	d.property = property
	return nil
}

// AddData writes one device property sample to IoTDB.
func (d *DataBaseConfig) AddData(data *common.DataModel) error {
	if d == nil || d.writer == nil {
		return errors.New("iotdb client is not initialized")
	}
	return d.writer.Write(data)
}

// CloseSession releases the shared sessions. The last device property using a
// session pool closes its connections.
func (d *DataBaseConfig) CloseSession() error {
	if d == nil || d.pool == nil {
		return nil
	}
	if d.IoTDBClientConfig != nil && d.IoTDBClientConfig.Model == modelTable && d.property != nil {
		unregisterProperty(d.IoTDBClientConfig, d.property.Namespace, d.property.DeviceName, d.property.PropertyName)
	}
	err := d.pool.release()
	d.pool = nil
	d.writer = nil
	d.property = nil
	return err
}

func passwordFromEnv() string {
	if password := os.Getenv(iotdbPasswordEnv); password != "" {
		return password
	}
	return os.Getenv(fallbackPasswordEnv)
}

func splitAddr(addr string) (string, string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", "", fmt.Errorf("invalid iotdb addr %q, expected host:port: %w", addr, err)
	}
	if host == "" {
		return "", "", fmt.Errorf("invalid iotdb addr %q: host is empty", addr)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return "", "", fmt.Errorf("invalid iotdb addr %q: port must be between 1 and 65535", addr)
	}
	return host, port, nil
}

func isValidIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if isLetter || (i > 0 && isDigit) {
			continue
		}
		return false
	}
	return true
}

// quoteTableIdentifier quotes a table model identifier. IoTDB stores table
// names in lower case, so the name is lower-cased before quoting to keep the
// name used in DDL, DESC and Tablet inserts identical.
func quoteTableIdentifier(name string) (string, string, error) {
	if name == "" {
		return "", "", errors.New("iotdb table name is empty")
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '"' || r == '\\' {
			return "", "", fmt.Errorf("invalid iotdb table name %q", name)
		}
	}
	lower := strings.ToLower(name)
	return lower, `"` + lower + `"`, nil
}

func quotePathNode(name string) (string, error) {
	if name == "" {
		return "", errors.New("iotdb path node is empty")
	}
	for _, r := range name {
		if unicode.IsControl(r) || r == '`' || r == '\\' {
			return "", fmt.Errorf("invalid iotdb path node %q", name)
		}
	}
	return "`" + name + "`", nil
}

func newIoTDBValueType(dataType string) (iotdbValueType, error) {
	switch strings.ToLower(strings.TrimSpace(dataType)) {
	case "", "string", "text":
		return iotdbValueType{clientType: client.STRING, sqlType: "STRING", encoding: "PLAIN"}, nil
	case "int", "integer":
		return iotdbValueType{clientType: client.INT64, sqlType: "INT64", encoding: "RLE"}, nil
	case "float":
		return iotdbValueType{clientType: client.FLOAT, sqlType: "FLOAT", encoding: "GORILLA"}, nil
	case "double":
		return iotdbValueType{clientType: client.DOUBLE, sqlType: "DOUBLE", encoding: "GORILLA"}, nil
	case "boolean", "bool":
		return iotdbValueType{clientType: client.BOOLEAN, sqlType: "BOOLEAN", encoding: "RLE"}, nil
	default:
		return iotdbValueType{}, fmt.Errorf("unsupported iotdb data type %q", dataType)
	}
}

// parseValue converts the mapper string value to the IoTDB value. Numbers and
// booleans must be well formed: empty strings, values outside the INT64 or
// FLOAT range and NaN/Inf are rejected instead of being written as a different
// value. Strings are written unchanged, including the empty string.
func (t iotdbValueType) parseValue(raw string) (interface{}, error) {
	switch t.clientType {
	case client.INT64:
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse value %q as int64: %w", raw, err)
		}
		return value, nil
	case client.FLOAT:
		value, err := strconv.ParseFloat(raw, 32)
		if err != nil {
			return nil, fmt.Errorf("parse value %q as float: %w", raw, err)
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("parse value %q as float: not a finite number", raw)
		}
		if value == 0 {
			// ParseFloat rounds to float32, so a non-zero input that becomes
			// zero is an underflow.
			if exact, _ := strconv.ParseFloat(raw, 64); exact != 0 {
				return nil, fmt.Errorf("parse value %q as float: value is too small for FLOAT", raw)
			}
		}
		return float32(value), nil
	case client.DOUBLE:
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("parse value %q as double: %w", raw, err)
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("parse value %q as double: not a finite number", raw)
		}
		return value, nil
	case client.BOOLEAN:
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("parse value %q as boolean: %w", raw, err)
		}
		return value, nil
	case client.STRING:
		return raw, nil
	default:
		return nil, fmt.Errorf("unsupported iotdb data type %d", t.clientType)
	}
}

func detectTimestampPrecision(session iotdbSession) (int, error) {
	rows, err := session.QueryRows("SHOW CURRENT_TIMESTAMP")
	if err != nil {
		return 0, fmt.Errorf("read iotdb current timestamp: %w", err)
	}
	if len(rows) == 0 {
		return 0, errors.New("SHOW CURRENT_TIMESTAMP returned no rows")
	}
	text, ok := rowValue(rows[0], "CurrentTimestamp")
	if !ok {
		if len(rows[0]) != 1 {
			return 0, errors.New("SHOW CURRENT_TIMESTAMP returned no CurrentTimestamp column")
		}
		for _, value := range rows[0] {
			text = value
		}
	}
	return parseTimestampPrecision(text)
}

func parseTimestampPrecision(text string) (int, error) {
	text = strings.TrimSpace(text)
	dot := strings.IndexByte(text, '.')
	if dot < 0 {
		return 0, fmt.Errorf("cannot determine iotdb timestamp precision from %q", text)
	}
	end := dot + 1
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	digits := end - dot - 1
	switch digits {
	case 3, 6, 9:
		return digits, nil
	default:
		return 0, fmt.Errorf("unsupported iotdb timestamp precision: %q has %d fractional-second digits", text, digits)
	}
}

func timestampForPrecision(timestampMs int64, precision int) (int64, error) {
	switch precision {
	case 3:
		return timestampMs, nil
	case 6:
		return timestampMs * 1000, nil
	case 9:
		return timestampMs * 1000000, nil
	default:
		return 0, fmt.Errorf("unsupported iotdb timestamp precision %d", precision)
	}
}
