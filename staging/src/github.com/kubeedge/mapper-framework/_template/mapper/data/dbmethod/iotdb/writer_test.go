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
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apache/iotdb-client-go/v2/client"

	"github.com/kubeedge/mapper-framework/pkg/common"
)

// fakeServer simulates the schema and data of an IoTDB server shared by all
// fake sessions opened against it.
type fakeServer struct {
	mu        sync.Mutex
	precision string
	tables    map[string][]map[string]string
	series    map[string]string
	ddlErr    error
	openErr   error
	opened    int
	sessions  []*fakeSession
	insertErr []error
	// blockInsert makes inserts wait until it is closed, like a call on a
	// connection that was dropped silently.
	blockInsert chan struct{}
}

func newFakeServer() *fakeServer {
	return &fakeServer{
		precision: "2026-12-21T07:43:53.511Z",
		tables:    map[string][]map[string]string{},
		series:    map[string]string{},
	}
}

func (s *fakeServer) open(*IoTDBClientConfig) (iotdbSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return nil, s.openErr
	}
	s.opened++
	session := &fakeSession{server: s}
	s.sessions = append(s.sessions, session)
	return session, nil
}

type fakeSession struct {
	server  *fakeServer
	sqls    []string
	tablets []*client.Tablet
	records [][]interface{}
	devices []string
	times   []int64
	closed  bool
}

func (f *fakeSession) nextInsertErr() error {
	if len(f.server.insertErr) == 0 {
		return nil
	}
	err := f.server.insertErr[0]
	f.server.insertErr = f.server.insertErr[1:]
	return err
}

func (f *fakeSession) Insert(tablet *client.Tablet) error {
	f.waitIfBlocked()
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	if err := f.nextInsertErr(); err != nil {
		return err
	}
	f.tablets = append(f.tablets, tablet)
	return nil
}

func (f *fakeSession) InsertRecord(deviceID string, measurements []string, dataTypes []client.TSDataType, values []interface{}, timestamp int64) error {
	f.waitIfBlocked()
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	if err := f.nextInsertErr(); err != nil {
		return err
	}
	f.devices = append(f.devices, deviceID+"."+measurements[0])
	f.records = append(f.records, values)
	f.times = append(f.times, timestamp)
	return nil
}

func (f *fakeSession) ExecuteNonQueryStatement(sql string) error {
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	f.sqls = append(f.sqls, sql)
	if f.server.ddlErr != nil {
		return f.server.ddlErr
	}
	switch {
	case strings.HasPrefix(sql, "CREATE TABLE IF NOT EXISTS "):
		rest := strings.TrimPrefix(sql, "CREATE TABLE IF NOT EXISTS ")
		name := rest[:strings.Index(rest, " (")]
		if _, ok := f.server.tables[name]; ok {
			return nil
		}
		valueType := strings.Fields(rest[strings.Index(rest, `"value" `):])[1]
		f.server.tables[name] = []map[string]string{
			{"ColumnName": "time", "DataType": "TIMESTAMP", "Category": "TIME"},
			{"ColumnName": "namespace", "DataType": "STRING", "Category": "TAG"},
			{"ColumnName": "device", "DataType": "STRING", "Category": "TAG"},
			{"ColumnName": "value", "DataType": valueType, "Category": "FIELD"},
		}
	case strings.HasPrefix(sql, "CREATE TIMESERIES "):
		rest := strings.TrimPrefix(sql, "CREATE TIMESERIES ")
		path := rest[:strings.Index(rest, " WITH")]
		dataType := rest[strings.Index(rest, "DATATYPE=")+len("DATATYPE="):]
		dataType = dataType[:strings.Index(dataType, ",")]
		if _, ok := f.server.series[path]; ok {
			return &client.ExecutionError{Code: client.TimeseriesAlreadyExist, Message: "already exist"}
		}
		f.server.series[path] = dataType
	}
	return nil
}

func (f *fakeSession) QueryRows(sql string) ([]map[string]string, error) {
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	f.sqls = append(f.sqls, sql)
	switch {
	case sql == "SHOW CURRENT_TIMESTAMP":
		return []map[string]string{{"CurrentTimestamp": f.server.precision}}, nil
	case strings.HasPrefix(sql, "DESC "):
		rows, ok := f.server.tables[strings.TrimPrefix(sql, "DESC ")]
		if !ok {
			return nil, &client.ExecutionError{Code: 550, Message: "table does not exist"}
		}
		return rows, nil
	case strings.HasPrefix(sql, "SHOW TIMESERIES "):
		dataType, ok := f.server.series[strings.TrimPrefix(sql, "SHOW TIMESERIES ")]
		if !ok {
			return nil, nil
		}
		return []map[string]string{{"DataType": dataType}}, nil
	}
	return nil, errors.New("unexpected query " + sql)
}

func (f *fakeSession) waitIfBlocked() {
	f.server.mu.Lock()
	block := f.server.blockInsert
	f.server.mu.Unlock()
	if block != nil {
		<-block
	}
}

func (f *fakeSession) isClosed() bool {
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	return f.closed
}

func (f *fakeSession) Close() error {
	f.server.mu.Lock()
	defer f.server.mu.Unlock()
	f.closed = true
	return nil
}

func newTestPool(server *fakeServer, model string) *sessionPool {
	p := newSessionPool(IoTDBClientConfig{Addr: "127.0.0.1:6667", Database: "kubeedge", UserName: "root", Model: model}, 2)
	p.open = server.open
	p.refs = 1
	return p
}

func newTestData() *common.DataModel {
	return &common.DataModel{
		Namespace:    "default",
		DeviceName:   "temp-dev",
		PropertyName: "Temperature",
		Value:        "23.5",
		Type:         "double",
		TimeStamp:    1700000000000,
	}
}

func TestTableWriter(t *testing.T) {
	server := newFakeServer()
	pool := newTestPool(server, modelTable)
	data := newTestData()
	writer, err := newTableWriter(pool, "kubeedge", data, "double")
	if err != nil {
		t.Fatalf("newTableWriter() error = %v", err)
	}
	session := server.sessions[0]
	wantSQL := `CREATE TABLE IF NOT EXISTS kubeedge."temperature" ("namespace" STRING TAG, "device" STRING TAG, "value" DOUBLE FIELD)`
	if !containsString(session.sqls, wantSQL) {
		t.Fatalf("table DDL = %v, want %s", session.sqls, wantSQL)
	}
	if err := writer.Write(data); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if len(session.tablets) != 1 {
		t.Fatalf("tablet count = %d, want 1", len(session.tablets))
	}
	tablet := session.tablets[0]
	if !reflect.DeepEqual(tablet.GetMeasurements(), []string{"namespace", "device", "value"}) {
		t.Errorf("tablet measurements = %v", tablet.GetMeasurements())
	}
	for column, want := range []interface{}{"default", "temp-dev", 23.5} {
		got, err := tablet.GetValueAt(column, 0)
		if err != nil {
			t.Fatalf("GetValueAt(%d) error = %v", column, err)
		}
		if got != want {
			t.Errorf("tablet column %d = %#v, want %#v", column, got, want)
		}
	}
	if err := pool.release(); err != nil {
		t.Fatalf("release() error = %v", err)
	}
	if !session.closed {
		t.Errorf("table session was not closed")
	}
}

func TestTableWriterDistinctDevicesShareTable(t *testing.T) {
	server := newFakeServer()
	pool := newTestPool(server, modelTable)
	first := &common.DataModel{Namespace: "ns_a", DeviceName: "b", PropertyName: "c", Value: "1", TimeStamp: 1}
	second := &common.DataModel{Namespace: "ns", DeviceName: "a_b", PropertyName: "c", Value: "2", TimeStamp: 1}
	for _, data := range []*common.DataModel{first, second} {
		writer, err := newTableWriter(pool, "kubeedge", data, "int")
		if err != nil {
			t.Fatalf("newTableWriter() error = %v", err)
		}
		if err := writer.Write(data); err != nil {
			t.Fatalf("Write() error = %v", err)
		}
	}
	var tags [][2]interface{}
	for _, session := range server.sessions {
		for _, tablet := range session.tablets {
			ns, _ := tablet.GetValueAt(0, 0)
			dev, _ := tablet.GetValueAt(1, 0)
			tags = append(tags, [2]interface{}{ns, dev})
		}
	}
	want := [][2]interface{}{{"ns_a", "b"}, {"ns", "a_b"}}
	if !reflect.DeepEqual(tags, want) {
		t.Errorf("written tags = %v, want %v", tags, want)
	}
}

func TestTableWriterTypeMismatch(t *testing.T) {
	server := newFakeServer()
	pool := newTestPool(server, modelTable)
	data := newTestData()
	if _, err := newTableWriter(pool, "kubeedge", data, "int"); err != nil {
		t.Fatalf("newTableWriter(int) error = %v", err)
	}
	_, err := newTableWriter(pool, "kubeedge", data, "double")
	if err == nil || !strings.Contains(err.Error(), `column "value" is INT64 FIELD`) || !strings.Contains(err.Error(), "requires DOUBLE FIELD") {
		t.Fatalf("newTableWriter(double) error = %v, want type mismatch", err)
	}
	if isRetryable(err) {
		t.Errorf("type mismatch should not be retryable")
	}

	server.tables[`kubeedge."legacy"`] = []map[string]string{
		{"ColumnName": "time", "DataType": "TIMESTAMP", "Category": "TIME"},
		{"ColumnName": "value", "DataType": "DOUBLE", "Category": "FIELD"},
	}
	data.PropertyName = "legacy"
	if _, err := newTableWriter(pool, "kubeedge", data, "double"); err == nil || !strings.Contains(err.Error(), `no "namespace" column`) {
		t.Errorf("newTableWriter(legacy) error = %v, want missing column", err)
	}
}

func TestTableWriterErrors(t *testing.T) {
	server := newFakeServer()
	server.ddlErr = &client.ExecutionError{Code: client.NoPermission, Message: "no permission"}
	if _, err := newTableWriter(newTestPool(server, modelTable), "kubeedge", newTestData(), "double"); err == nil {
		t.Errorf("newTableWriter() error = nil, want DDL error")
	}

	server = newFakeServer()
	pool := newTestPool(server, modelTable)
	data := newTestData()
	writer, err := newTableWriter(pool, "kubeedge", data, "double")
	if err != nil {
		t.Fatalf("newTableWriter() error = %v", err)
	}
	data.Value = "not-double"
	if err := writer.Write(data); err == nil {
		t.Errorf("Write() error = nil, want value error")
	}
	if len(server.sessions[0].tablets) != 0 {
		t.Errorf("tablet count = %d, want 0", len(server.sessions[0].tablets))
	}

	data = newTestData()
	data.PropertyName = `bad"property`
	if _, err := newTableWriter(newTestPool(newFakeServer(), modelTable), "kubeedge", data, "double"); err == nil {
		t.Errorf("newTableWriter() error = nil, want invalid table name error")
	}
}

func TestTreeWriter(t *testing.T) {
	server := newFakeServer()
	server.precision = "2026-12-21T07:43:53.123456Z"
	pool := newTestPool(server, modelTree)
	data := newTestData()
	data.PropertyName = "temp.value"
	data.Value = "7"
	writer, err := newTreeWriter(pool, "kubeedge", data, "int")
	if err != nil {
		t.Fatalf("newTreeWriter() error = %v", err)
	}
	session := server.sessions[0]
	wantSQL := "CREATE TIMESERIES root.kubeedge.`default`.`temp-dev`.`temp.value` WITH DATATYPE=INT64, ENCODING=RLE"
	if !containsString(session.sqls, wantSQL) {
		t.Fatalf("timeseries DDL = %v, want %s", session.sqls, wantSQL)
	}
	if err := writer.Write(data); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if !reflect.DeepEqual(session.devices, []string{"root.kubeedge.`default`.`temp-dev`.`temp.value`"}) {
		t.Errorf("devices = %v", session.devices)
	}
	if !reflect.DeepEqual(session.records[0], []interface{}{int64(7)}) {
		t.Errorf("values = %#v", session.records[0])
	}
	if session.times[0] != 1700000000000000 {
		t.Errorf("timestamp = %d, want 1700000000000000", session.times[0])
	}
}

func TestTreeWriterExistingTimeseries(t *testing.T) {
	server := newFakeServer()
	pool := newTestPool(server, modelTree)
	if _, err := newTreeWriter(pool, "kubeedge", newTestData(), "double"); err != nil {
		t.Fatalf("newTreeWriter() error = %v", err)
	}
	if _, err := newTreeWriter(pool, "kubeedge", newTestData(), "double"); err != nil {
		t.Errorf("newTreeWriter() error = %v, want nil for existing timeseries of the same type", err)
	}
	_, err := newTreeWriter(pool, "kubeedge", newTestData(), "int")
	if err == nil || !strings.Contains(err.Error(), "is DOUBLE, but the device property requires INT64") {
		t.Errorf("newTreeWriter(int) error = %v, want type mismatch", err)
	}

	server = newFakeServer()
	server.ddlErr = &client.ExecutionError{Code: client.NoPermission, Message: "permission denied"}
	if _, err := newTreeWriter(newTestPool(server, modelTree), "kubeedge", newTestData(), "double"); err == nil {
		t.Errorf("newTreeWriter() error = nil, want DDL error")
	}
}

func TestPoolReconnectsAfterLostSession(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{name: "connection error", err: errors.New("broken pipe")},
		{name: "database lost", err: &client.ExecutionError{Code: client.SemanticError, Message: "database is not specified"}},
		{name: "not logged in", err: &client.ExecutionError{Code: client.NotLogin, Message: "not login"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := newFakeServer()
			pool := newTestPool(server, modelTable)
			writer, err := newTableWriter(pool, "kubeedge", newTestData(), "double")
			if err != nil {
				t.Fatalf("newTableWriter() error = %v", err)
			}
			server.insertErr = []error{tt.err}
			if err := writer.Write(newTestData()); err != nil {
				t.Fatalf("Write() error = %v, want retry on a new session", err)
			}
			if server.opened != 2 || !server.sessions[0].closed {
				t.Errorf("opened = %d, first closed = %v, want a rebuilt session", server.opened, server.sessions[0].closed)
			}
			if len(server.sessions[1].tablets) != 1 {
				t.Errorf("rebuilt session tablets = %d, want 1", len(server.sessions[1].tablets))
			}
		})
	}
}

func TestPoolKeepsSessionOnServerError(t *testing.T) {
	server := newFakeServer()
	pool := newTestPool(server, modelTree)
	writer, err := newTreeWriter(pool, "kubeedge", newTestData(), "double")
	if err != nil {
		t.Fatalf("newTreeWriter() error = %v", err)
	}
	server.insertErr = []error{&client.ExecutionError{Code: client.MetadataError, Message: "type mismatch"}}
	if err := writer.Write(newTestData()); err == nil {
		t.Fatalf("Write() error = nil, want server error")
	}
	if server.opened != 1 || server.sessions[0].closed {
		t.Errorf("opened = %d, closed = %v, want the session to be kept", server.opened, server.sessions[0].closed)
	}
}

func TestPoolReconnectBackoff(t *testing.T) {
	server := newFakeServer()
	pool := newTestPool(server, modelTable)
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	pool.now = func() time.Time { return now }
	writer, err := newTableWriter(pool, "kubeedge", newTestData(), "double")
	if err != nil {
		t.Fatalf("newTableWriter() error = %v", err)
	}

	server.insertErr = []error{errors.New("connection refused")}
	server.openErr = errors.New("connection refused")
	if err := writer.Write(newTestData()); err == nil {
		t.Fatalf("Write() error = nil, want connection error")
	}
	attempts := server.opened
	if err := writer.Write(newTestData()); err == nil || !strings.Contains(err.Error(), "next reconnect in") {
		t.Fatalf("Write() error = %v, want backoff error", err)
	}
	if server.opened != attempts {
		t.Errorf("reconnect attempted during backoff")
	}
	if got := reconnectDelay(1); got != minReconnectDelay {
		t.Errorf("reconnectDelay(1) = %s", got)
	}
	if got := reconnectDelay(20); got != maxReconnectDelay {
		t.Errorf("reconnectDelay(20) = %s", got)
	}

	server.openErr = nil
	now = now.Add(maxReconnectDelay)
	if err := writer.Write(newTestData()); err != nil {
		t.Fatalf("Write() after backoff error = %v", err)
	}
	last := server.sessions[len(server.sessions)-1]
	if len(last.tablets) != 1 {
		t.Errorf("tablets on reconnected session = %d, want 1", len(last.tablets))
	}
}

func TestSharedPoolAndPropertyCase(t *testing.T) {
	server := newFakeServer()
	restore := openSessionFunc
	openSessionFunc = server.open
	defer func() { openSessionFunc = restore }()

	config := `{"addr":"127.0.0.1:6667","database":"KubeEdge","model":"table"}`
	newClient := func() *DataBaseConfig {
		c, err := NewDataBaseClient([]byte(config))
		if err != nil {
			t.Fatalf("NewDataBaseClient() error = %v", err)
		}
		return c
	}
	first, second, upper := newClient(), newClient(), newClient()
	if err := first.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "temperature"}, "double"); err != nil {
		t.Fatalf("InitDbClient(first) error = %v", err)
	}
	if err := second.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "humidity"}, "double"); err != nil {
		t.Fatalf("InitDbClient(second) error = %v", err)
	}
	if first.pool != second.pool {
		t.Errorf("device properties with the same config do not share a session pool")
	}
	err := upper.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "Temperature"}, "double")
	if err == nil || !strings.Contains(err.Error(), "case-insensitive") {
		t.Fatalf("InitDbClient(Temperature) error = %v, want case conflict", err)
	}
	if err := upper.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "other", PropertyName: "Temperature"}, "double"); err != nil {
		t.Fatalf("InitDbClient(other device) error = %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(c *DataBaseConfig) {
			defer wg.Done()
			data := &common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "temperature", Value: "1.5", TimeStamp: time.Now().UnixMilli()}
			if err := c.AddData(data); err != nil {
				t.Errorf("AddData() error = %v", err)
			}
		}([]*DataBaseConfig{first, second, upper}[i%3])
	}
	wg.Wait()
	if server.opened > defaultPoolSize {
		t.Errorf("opened %d sessions, want at most %d", server.opened, defaultPoolSize)
	}

	for _, c := range []*DataBaseConfig{first, second, upper} {
		if err := c.CloseSession(); err != nil {
			t.Fatalf("CloseSession() error = %v", err)
		}
	}
	for _, session := range server.sessions {
		if !session.closed {
			t.Errorf("session left open after the last device property closed")
		}
	}
	poolsMu.Lock()
	defer poolsMu.Unlock()
	if len(pools) != 0 || len(properties) != 0 {
		t.Errorf("pools = %d, properties = %d, want both empty", len(pools), len(properties))
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
