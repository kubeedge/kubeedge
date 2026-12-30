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
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/apache/iotdb-client-go/v2/client"

	"github.com/kubeedge/mapper-framework/pkg/common"
)

type testServer struct {
	addr     string
	host     string
	port     string
	user     string
	password string
}

func (s testServer) config() *client.Config {
	return &client.Config{Host: s.host, Port: s.port, UserName: s.user, Password: s.password, TimeZone: "UTC"}
}

func (s testServer) clientConfig(database, model string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"addr":%q,"database":%q,"userName":%q,"model":%q}`, s.addr, database, s.user, model))
}

func newTestServer(t *testing.T, addr string) testServer {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("invalid IoTDB address %q: %v", addr, err)
	}
	user := os.Getenv("IOTDB_TEST_USER")
	if user == "" {
		user = "root"
	}
	password := os.Getenv("IOTDB_TEST_PASSWORD")
	if password == "" {
		password = "root"
	}
	t.Setenv(iotdbPasswordEnv, password)
	return testServer{addr: addr, host: host, port: port, user: user, password: password}
}

func testDatabasePrefix() string {
	if prefix := os.Getenv("IOTDB_TEST_DATABASE_PREFIX"); prefix != "" {
		return prefix
	}
	return "kubeedge_it"
}

// createTestDatabases creates a table model and a tree model database and
// drops both when the test finishes.
func createTestDatabases(t *testing.T, server testServer, database string) {
	t.Helper()
	admin, err := client.NewTableSession(server.config(), false, defaultConnectionTimeout)
	if err != nil {
		t.Fatalf("connect to IoTDB: %v", err)
	}
	t.Cleanup(func() {
		_ = admin.ExecuteNonQueryStatement("DROP DATABASE IF EXISTS " + database)
		_ = admin.Close()
	})
	if err := admin.ExecuteNonQueryStatement("CREATE DATABASE " + database); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	tree := client.NewSession(server.config())
	if err := tree.Open(false, defaultConnectionTimeout); err != nil {
		t.Fatalf("connect tree session: %v", err)
	}
	t.Cleanup(func() {
		_ = tree.ExecuteNonQueryStatement("DELETE DATABASE root." + database)
		_ = tree.Close()
	})
	if err := tree.ExecuteNonQueryStatement("CREATE DATABASE root." + database); err != nil {
		t.Fatalf("create tree test database: %v", err)
	}
}

func queryTable(t *testing.T, server testServer, database, sql string) [][]string {
	t.Helper()
	config := server.config()
	config.Database = database
	session, err := client.NewTableSession(config, false, defaultConnectionTimeout)
	if err != nil {
		t.Fatalf("connect query session: %v", err)
	}
	defer func() {
		_ = session.Close()
	}()
	return queryStrings(t, sql, func(timeout *int64) (*client.SessionDataSet, error) {
		return session.ExecuteQueryStatement(sql, timeout)
	})
}

func queryTree(t *testing.T, server testServer, sql string) [][]string {
	t.Helper()
	session := client.NewSession(server.config())
	if err := session.Open(false, defaultConnectionTimeout); err != nil {
		t.Fatalf("connect tree session: %v", err)
	}
	defer func() {
		_ = session.Close()
	}()
	return queryStrings(t, sql, func(timeout *int64) (*client.SessionDataSet, error) {
		return session.ExecuteQueryStatement(sql, timeout)
	})
}

func queryStrings(t *testing.T, sql string, query func(*int64) (*client.SessionDataSet, error)) [][]string {
	t.Helper()
	timeout := int64(defaultQueryTimeoutMs)
	rows, err := query(&timeout)
	if err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	defer func() {
		_ = rows.Close()
	}()
	var result [][]string
	columns := rows.GetColumnNames()
	for {
		ok, err := rows.Next()
		if err != nil {
			t.Fatalf("query %q: %v", sql, err)
		}
		if !ok {
			return result
		}
		row := make([]string, 0, len(columns))
		for _, column := range columns {
			value, err := rows.GetString(column)
			if err != nil {
				t.Fatalf("query %q: read %s: %v", sql, column, err)
			}
			row = append(row, value)
		}
		result = append(result, row)
	}
}

func initClient(t *testing.T, raw json.RawMessage, data *common.DataModel, dataType string) *DataBaseConfig {
	t.Helper()
	dbConfig, err := NewDataBaseClient(raw)
	if err != nil {
		t.Fatalf("NewDataBaseClient() error = %v", err)
	}
	if err := dbConfig.InitDbClient(data, dataType); err != nil {
		t.Fatalf("InitDbClient(%s/%s/%s) error = %v", data.Namespace, data.DeviceName, data.PropertyName, err)
	}
	t.Cleanup(func() {
		_ = dbConfig.CloseSession()
	})
	return dbConfig
}

func TestIoTDBIntegration(t *testing.T) {
	addr := os.Getenv("IOTDB_TEST_ADDR")
	if addr == "" {
		t.Skip("set IOTDB_TEST_ADDR to run IoTDB integration tests")
	}
	server := newTestServer(t, addr)
	database := fmt.Sprintf("%s_%d", testDatabasePrefix(), time.Now().UnixNano())
	createTestDatabases(t, server, database)
	timestamp := time.Now().UnixMilli()

	t.Run("table model", func(t *testing.T) {
		raw := server.clientConfig(database, modelTable)
		devices := []*common.DataModel{
			{Namespace: "ns_a", DeviceName: "b", PropertyName: "Temperature", Value: "23.5", TimeStamp: timestamp},
			{Namespace: "ns", DeviceName: "a_b", PropertyName: "Temperature", Value: "24.5", TimeStamp: timestamp},
		}
		for _, data := range devices {
			dbConfig := initClient(t, raw, data, "double")
			if err := dbConfig.AddData(data); err != nil {
				t.Fatalf("AddData() error = %v", err)
			}
		}
		rows := queryTable(t, server, database, `SELECT time, "namespace", "device", value FROM "temperature" ORDER BY "namespace"`)
		want := [][]string{
			{time.UnixMilli(timestamp).UTC().Format("2006-01-02T15:04:05.000Z"), "ns", "a_b", "24.5"},
			{time.UnixMilli(timestamp).UTC().Format("2006-01-02T15:04:05.000Z"), "ns_a", "b", "23.5"},
		}
		if fmt.Sprint(rows) != fmt.Sprint(want) {
			t.Fatalf("table rows = %v, want %v", rows, want)
		}
	})

	t.Run("table model case conflict", func(t *testing.T) {
		raw := server.clientConfig(database, modelTable)
		initClient(t, raw, &common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "humidity"}, "double")
		dbConfig, err := NewDataBaseClient(raw)
		if err != nil {
			t.Fatalf("NewDataBaseClient() error = %v", err)
		}
		err = dbConfig.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "Humidity"}, "double")
		if err == nil || !strings.Contains(err.Error(), "case-insensitive") {
			t.Fatalf("InitDbClient(Humidity) error = %v, want case conflict", err)
		}
	})

	t.Run("table model type mismatch", func(t *testing.T) {
		raw := server.clientConfig(database, modelTable)
		initClient(t, raw, &common.DataModel{Namespace: "default", DeviceName: "dev1", PropertyName: "rate"}, "int")
		dbConfig, err := NewDataBaseClient(raw)
		if err != nil {
			t.Fatalf("NewDataBaseClient() error = %v", err)
		}
		err = dbConfig.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "dev2", PropertyName: "rate"}, "double")
		if err == nil || !strings.Contains(err.Error(), "requires DOUBLE FIELD") {
			t.Fatalf("InitDbClient(double) error = %v, want type mismatch", err)
		}
	})

	t.Run("tree model", func(t *testing.T) {
		raw := server.clientConfig(database, modelTree)
		data := &common.DataModel{Namespace: "default", DeviceName: "test-device", PropertyName: "temperature", Value: "24.5", TimeStamp: timestamp}
		dbConfig := initClient(t, raw, data, "double")
		if err := dbConfig.AddData(data); err != nil {
			t.Fatalf("AddData() error = %v", err)
		}
		rows := queryTree(t, server, fmt.Sprintf("SELECT `temperature` FROM root.%s.`default`.`test-device`", database))
		if len(rows) != 1 || rows[0][1] != "24.5" {
			t.Fatalf("tree rows = %v, want one row with 24.5", rows)
		}
	})

	t.Run("tree model type mismatch", func(t *testing.T) {
		raw := server.clientConfig(database, modelTree)
		dbConfig, err := NewDataBaseClient(raw)
		if err != nil {
			t.Fatalf("NewDataBaseClient() error = %v", err)
		}
		err = dbConfig.InitDbClient(&common.DataModel{Namespace: "default", DeviceName: "test-device", PropertyName: "temperature"}, "int")
		if err == nil || !strings.Contains(err.Error(), "is DOUBLE, but the device property requires INT64") {
			t.Fatalf("InitDbClient(int) error = %v, want type mismatch", err)
		}
	})
}

// TestIoTDBRestartRecovery starts a dedicated IoTDB container, restarts it
// while samples are written, and checks that writes recover without
// re-initializing the client. It needs the docker CLI.
func TestIoTDBRestartRecovery(t *testing.T) {
	image := os.Getenv("IOTDB_TEST_RESTART_IMAGE")
	if image == "" {
		t.Skip("set IOTDB_TEST_RESTART_IMAGE (for example apache/iotdb:2.0.10-standalone) to run the restart test")
	}
	prefix := os.Getenv("IOTDB_TEST_CONTAINER_PREFIX")
	if prefix == "" {
		prefix = "iotdb-it"
	}
	container := fmt.Sprintf("%s-restart-%d", prefix, time.Now().UnixNano())
	// Docker assigns a new random host port when a container restarts, so
	// publish a fixed free port.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := docker("run", "-d", "--name", container, "-p", addr+":6667", "-e", "dn_rpc_address=0.0.0.0", image); err != nil {
		t.Fatalf("start IoTDB container: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := docker("rm", "-f", container); err != nil {
			t.Errorf("remove IoTDB container %s: %v: %s", container, err, out)
		}
	})
	server := newTestServer(t, addr)

	database := fmt.Sprintf("%s_restart_%d", testDatabasePrefix(), time.Now().UnixNano())
	waitFor(t, 180*time.Second, func() error {
		session, err := client.NewTableSession(server.config(), false, defaultConnectionTimeout)
		if err != nil {
			return err
		}
		defer func() {
			_ = session.Close()
		}()
		return session.ExecuteNonQueryStatement("CREATE DATABASE IF NOT EXISTS " + database)
	})
	waitFor(t, 60*time.Second, func() error {
		session := client.NewSession(server.config())
		if err := session.Open(false, defaultConnectionTimeout); err != nil {
			return err
		}
		defer func() {
			_ = session.Close()
		}()
		err := session.ExecuteNonQueryStatement("CREATE DATABASE root." + database)
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "already") {
			return nil
		}
		return err
	})

	writers := map[string]*DataBaseConfig{}
	samples := map[string]*common.DataModel{}
	for _, model := range []string{modelTable, modelTree} {
		data := &common.DataModel{Namespace: "default", DeviceName: "dev", PropertyName: "counter"}
		writers[model] = initClient(t, server.clientConfig(database, model), data, "int")
		samples[model] = data
	}
	write := func(model string, value int) error {
		data := samples[model]
		data.SetValue(fmt.Sprint(value))
		data.SetTimeStamp()
		return writers[model].AddData(data)
	}
	value := 0
	for ; value < 3; value++ {
		for model := range writers {
			if err := write(model, value); err != nil {
				t.Fatalf("%s write before restart: %v", model, err)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	if out, err := docker("restart", container); err != nil {
		t.Fatalf("restart IoTDB container: %v: %s", err, out)
	}

	recovered := map[string]int{}
	deadline := time.Now().Add(180 * time.Second)
	for len(recovered) < len(writers) && time.Now().Before(deadline) {
		value++
		for model := range writers {
			if _, ok := recovered[model]; ok {
				continue
			}
			if err := write(model, value); err != nil {
				t.Logf("%s write after restart: %v", model, err)
				continue
			}
			recovered[model] = value
		}
		time.Sleep(time.Second)
	}
	for model := range writers {
		if _, ok := recovered[model]; !ok {
			t.Fatalf("%s writes did not recover within the deadline", model)
		}
	}
	for i := 0; i < 3; i++ {
		value++
		for model := range writers {
			time.Sleep(2 * time.Millisecond)
			if err := write(model, value); err != nil {
				t.Fatalf("%s write after recovery: %v", model, err)
			}
		}
	}

	tableRows := queryTable(t, server, database, `SELECT value FROM "counter" WHERE "namespace"='default' AND "device"='dev' ORDER BY time`)
	treeRows := queryTree(t, server, fmt.Sprintf("SELECT `counter` FROM root.%s.`default`.`dev`", database))
	for model, rows := range map[string][][]string{modelTable: tableRows, modelTree: treeRows} {
		last := rows[len(rows)-1]
		if got := last[len(last)-1]; got != fmt.Sprint(value) {
			t.Errorf("%s last value = %s, want %d", model, got, value)
		}
		var hasRecovered bool
		for _, row := range rows {
			if row[len(row)-1] == fmt.Sprint(recovered[model]) {
				hasRecovered = true
			}
		}
		if !hasRecovered {
			t.Errorf("%s rows do not contain the first value written after restart (%d): %v", model, recovered[model], rows)
		}
	}
}

func waitFor(t *testing.T, timeout time.Duration, fn func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var err error
	for time.Now().Before(deadline) {
		if err = fn(); err == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("timed out after %s: %v", timeout, err)
}
