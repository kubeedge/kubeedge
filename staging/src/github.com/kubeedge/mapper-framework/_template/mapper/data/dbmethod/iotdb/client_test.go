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
	"testing"

	"github.com/apache/iotdb-client-go/v2/client"
)

func TestNewDataBaseClient(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantErr      bool
		wantModel    string
		wantDatabase string
		wantUserName string
	}{
		{
			name:         "table model defaults",
			raw:          `{"addr":"127.0.0.1:6667","database":"kubeedge"}`,
			wantModel:    modelTable,
			wantDatabase: "kubeedge",
			wantUserName: defaultUsername,
		},
		{
			name:         "table model database is lower-cased",
			raw:          `{"addr":"127.0.0.1:6667","database":"KubeEdge"}`,
			wantModel:    modelTable,
			wantDatabase: "kubeedge",
			wantUserName: defaultUsername,
		},
		{
			name:         "tree model with root prefix",
			raw:          `{"addr":"127.0.0.1:6667","database":"root.kubeedge","userName":"edge","model":"TREE"}`,
			wantModel:    modelTree,
			wantDatabase: "kubeedge",
			wantUserName: "edge",
		},
		{
			name:    "empty config",
			raw:     `{}`,
			wantErr: true,
		},
		{
			name:    "invalid json",
			raw:     `{"addr":`,
			wantErr: true,
		},
		{
			name:    "missing port",
			raw:     `{"addr":"127.0.0.1","database":"kubeedge"}`,
			wantErr: true,
		},
		{
			name:    "invalid port",
			raw:     `{"addr":"127.0.0.1:70000","database":"kubeedge"}`,
			wantErr: true,
		},
		{
			name:    "invalid database",
			raw:     `{"addr":"127.0.0.1:6667","database":"kube-edge"}`,
			wantErr: true,
		},
		{
			name:    "unsupported model",
			raw:     `{"addr":"127.0.0.1:6667","database":"kubeedge","model":"relational"}`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewDataBaseClient(json.RawMessage(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("NewDataBaseClient() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewDataBaseClient() error = %v", err)
			}
			if got.IoTDBClientConfig.Model != tt.wantModel {
				t.Errorf("Model = %q, want %q", got.IoTDBClientConfig.Model, tt.wantModel)
			}
			if got.IoTDBClientConfig.Database != tt.wantDatabase {
				t.Errorf("Database = %q, want %q", got.IoTDBClientConfig.Database, tt.wantDatabase)
			}
			if got.IoTDBClientConfig.UserName != tt.wantUserName {
				t.Errorf("UserName = %q, want %q", got.IoTDBClientConfig.UserName, tt.wantUserName)
			}
		})
	}
}

func TestPasswordFromEnv(t *testing.T) {
	t.Setenv(fallbackPasswordEnv, "fallback")
	t.Setenv(iotdbPasswordEnv, "")
	if got := passwordFromEnv(); got != "fallback" {
		t.Errorf("passwordFromEnv() = %q, want fallback", got)
	}
	t.Setenv(iotdbPasswordEnv, "iotdb")
	if got := passwordFromEnv(); got != "iotdb" {
		t.Errorf("passwordFromEnv() = %q, want iotdb", got)
	}
}

func TestParseTimestampPrecision(t *testing.T) {
	tests := []struct {
		text    string
		want    int
		wantErr bool
	}{
		{text: "2026-12-21T15:43:53.511+08:00", want: 3},
		{text: "2026-12-21T07:43:53.123456Z", want: 6},
		{text: "2026-12-21T07:43:53.123456789Z", want: 9},
		{text: "2026-12-21T07:43:53Z", wantErr: true},
		{text: "2026-12-21T07:43:53.12Z", wantErr: true},
	}
	for _, tt := range tests {
		got, err := parseTimestampPrecision(tt.text)
		if tt.wantErr {
			if err == nil {
				t.Errorf("parseTimestampPrecision(%q) error = nil, want error", tt.text)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseTimestampPrecision(%q) error = %v", tt.text, err)
		}
		if got != tt.want {
			t.Errorf("parseTimestampPrecision(%q) = %d, want %d", tt.text, got, tt.want)
		}
	}
}

func TestTimestampForPrecision(t *testing.T) {
	tests := []struct {
		timestampMs int64
		precision   int
		want        int64
		wantErr     bool
	}{
		{timestampMs: 1700000000000, precision: 3, want: 1700000000000},
		{timestampMs: 1700000000000, precision: 6, want: 1700000000000000},
		{timestampMs: 1700000000000, precision: 9, want: 1700000000000000000},
		{timestampMs: 1700000000000, precision: 0, wantErr: true},
	}
	for _, tt := range tests {
		got, err := timestampForPrecision(tt.timestampMs, tt.precision)
		if tt.wantErr {
			if err == nil {
				t.Errorf("timestampForPrecision(%d, %d) error = nil, want error", tt.timestampMs, tt.precision)
			}
			continue
		}
		if err != nil {
			t.Errorf("timestampForPrecision(%d, %d) error = %v", tt.timestampMs, tt.precision, err)
		}
		if got != tt.want {
			t.Errorf("timestampForPrecision(%d, %d) = %d, want %d", tt.timestampMs, tt.precision, got, tt.want)
		}
	}
}

func TestIoTDBValueType(t *testing.T) {
	tests := []struct {
		dataType string
		client   client.TSDataType
		sqlType  string
		raw      string
		want     interface{}
	}{
		{dataType: "int", client: client.INT64, sqlType: "INT64", raw: "42", want: int64(42)},
		{dataType: "float", client: client.FLOAT, sqlType: "FLOAT", raw: "1.5", want: float32(1.5)},
		{dataType: "double", client: client.DOUBLE, sqlType: "DOUBLE", raw: "2.5", want: 2.5},
		{dataType: "boolean", client: client.BOOLEAN, sqlType: "BOOLEAN", raw: "true", want: true},
		{dataType: "string", client: client.STRING, sqlType: "STRING", raw: "hello", want: "hello"},
		{dataType: "", client: client.STRING, sqlType: "STRING", raw: "hello", want: "hello"},
	}
	for _, tt := range tests {
		valueType, err := newIoTDBValueType(tt.dataType)
		if err != nil {
			t.Fatalf("newIoTDBValueType(%q) error = %v", tt.dataType, err)
		}
		if valueType.clientType != tt.client || valueType.sqlType != tt.sqlType {
			t.Errorf("newIoTDBValueType(%q) = %+v, want client=%v sqlType=%s", tt.dataType, valueType, tt.client, tt.sqlType)
		}
		got, err := valueType.parseValue(tt.raw)
		if err != nil {
			t.Fatalf("parseValue(%q) error = %v", tt.raw, err)
		}
		if got != tt.want {
			t.Errorf("parseValue(%q) = %#v, want %#v", tt.raw, got, tt.want)
		}
	}
	if _, err := newIoTDBValueType("object"); err == nil {
		t.Errorf("newIoTDBValueType(object) error = nil, want error")
	}
	valueType, _ := newIoTDBValueType("int")
	if _, err := valueType.parseValue("not-int"); err == nil {
		t.Errorf("parseValue(not-int) error = nil, want error")
	}
}

func TestQuoteIdentifiers(t *testing.T) {
	name, table, err := quoteTableIdentifier("Temp.Value")
	if err != nil {
		t.Fatalf("quoteTableIdentifier() error = %v", err)
	}
	if name != "temp.value" || table != `"temp.value"` {
		t.Errorf("quoteTableIdentifier() = %s, %s", name, table)
	}
	if _, _, err := quoteTableIdentifier(`bad"name`); err == nil {
		t.Errorf("quoteTableIdentifier() error = nil, want error")
	}
	node, err := quotePathNode("temp.value")
	if err != nil {
		t.Fatalf("quotePathNode() error = %v", err)
	}
	if node != "`temp.value`" {
		t.Errorf("quotePathNode() = %s", node)
	}
	if _, err := quotePathNode("bad`name"); err == nil {
		t.Errorf("quotePathNode() error = nil, want error")
	}
}

func TestParseValueEdgeCases(t *testing.T) {
	tests := []struct {
		dataType string
		raw      string
		want     interface{}
		wantErr  bool
	}{
		{dataType: "int", raw: "", wantErr: true},
		{dataType: "int", raw: " 1", wantErr: true},
		{dataType: "int", raw: "9223372036854775807", want: int64(9223372036854775807)},
		{dataType: "int", raw: "18446744073709551615", wantErr: true},
		{dataType: "int", raw: "1.5", wantErr: true},
		{dataType: "float", raw: "", wantErr: true},
		{dataType: "float", raw: "3.4028235e38", want: float32(3.4028235e38)},
		{dataType: "float", raw: "1e40", wantErr: true},
		{dataType: "float", raw: "-1e40", wantErr: true},
		{dataType: "float", raw: "1e-50", wantErr: true},
		{dataType: "float", raw: "0", want: float32(0)},
		{dataType: "float", raw: "NaN", wantErr: true},
		{dataType: "double", raw: "1e400", wantErr: true},
		{dataType: "double", raw: "Inf", wantErr: true},
		{dataType: "double", raw: "", wantErr: true},
		{dataType: "boolean", raw: "1", want: true},
		{dataType: "boolean", raw: "0", want: false},
		{dataType: "boolean", raw: "t", want: true},
		{dataType: "boolean", raw: "F", want: false},
		{dataType: "boolean", raw: "TRUE", want: true},
		{dataType: "boolean", raw: "yes", wantErr: true},
		{dataType: "boolean", raw: "", wantErr: true},
		{dataType: "string", raw: "", want: ""},
	}
	for _, tt := range tests {
		valueType, err := newIoTDBValueType(tt.dataType)
		if err != nil {
			t.Fatalf("newIoTDBValueType(%q) error = %v", tt.dataType, err)
		}
		got, err := valueType.parseValue(tt.raw)
		if tt.wantErr {
			if err == nil {
				t.Errorf("parseValue(%s, %q) = %#v, want error", tt.dataType, tt.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseValue(%s, %q) error = %v", tt.dataType, tt.raw, err)
			continue
		}
		if got != tt.want {
			t.Errorf("parseValue(%s, %q) = %#v, want %#v", tt.dataType, tt.raw, got, tt.want)
		}
	}
}

func TestNeedsReconnect(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{err: nil, want: false},
		{err: errors.New("EOF"), want: true},
		{err: &client.ExecutionError{Code: client.SemanticError, Message: "database is not specified"}, want: true},
		{err: &client.ExecutionError{Code: client.SemanticError, Message: "column not found"}, want: false},
		{err: &client.ExecutionError{Code: client.SqlParseError, Message: "mismatched input"}, want: true},
		{err: &client.ExecutionError{Code: client.NotLogin, Message: "not login"}, want: true},
		{err: &client.ExecutionError{Code: client.MetadataError, Message: "type mismatch"}, want: false},
		{err: &client.BatchError{Message: "batch"}, want: false},
		{err: permanent("schema mismatch"), want: false},
	}
	for _, tt := range tests {
		if got := needsReconnect(tt.err); got != tt.want {
			t.Errorf("needsReconnect(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}
