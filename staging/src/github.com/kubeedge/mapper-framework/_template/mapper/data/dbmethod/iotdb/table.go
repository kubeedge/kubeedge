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
	"fmt"
	"strings"

	"github.com/apache/iotdb-client-go/v2/client"

	"github.com/kubeedge/mapper-framework/pkg/common"
)

const (
	namespaceColumn = "namespace"
	deviceColumn    = "device"
	valueColumn     = "value"
)

// tableWriter writes a device property to the table named after the property.
// The namespace and device name are TAG columns, so every device that reports
// the property has its own series in the same table.
type tableWriter struct {
	pool         *sessionPool
	tableName    string
	sqlTableName string
	namespace    string
	device       string
	valueType    iotdbValueType
}

func newTableWriter(pool *sessionPool, database string, data *common.DataModel, dataType string) (*tableWriter, error) {
	if data == nil {
		return nil, errors.New("device data is nil")
	}
	valueType, err := newIoTDBValueType(dataType)
	if err != nil {
		return nil, err
	}
	tableName, quoted, err := quoteTableIdentifier(data.PropertyName)
	if err != nil {
		return nil, err
	}
	writer := &tableWriter{
		pool:         pool,
		tableName:    tableName,
		sqlTableName: database + "." + quoted,
		namespace:    data.Namespace,
		device:       data.DeviceName,
		valueType:    valueType,
	}
	if err := pool.withSession(writer.ensureTable); err != nil {
		return nil, err
	}
	return writer, nil
}

// ensureTable creates the table when it does not exist and verifies that an
// existing table has the expected columns and value type.
func (w *tableWriter) ensureTable(session iotdbSession) error {
	columns, descErr := describeTable(session, w.sqlTableName)
	if descErr != nil && needsReconnect(descErr) {
		return descErr
	}
	if descErr != nil {
		sql := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s ("%s" STRING TAG, "%s" STRING TAG, "%s" %s FIELD)`,
			w.sqlTableName, namespaceColumn, deviceColumn, valueColumn, w.valueType.sqlType)
		if err := session.ExecuteNonQueryStatement(sql); err != nil {
			if needsReconnect(err) {
				return err
			}
			return fmt.Errorf("create iotdb table %s: %w", w.sqlTableName, err)
		}
		var err error
		columns, err = describeTable(session, w.sqlTableName)
		if err != nil {
			if needsReconnect(err) {
				return err
			}
			return fmt.Errorf("describe iotdb table %s: %w", w.sqlTableName, err)
		}
	}
	return w.checkColumns(columns)
}

type tableColumn struct {
	dataType string
	category string
}

func describeTable(session iotdbSession, sqlTableName string) (map[string]tableColumn, error) {
	rows, err := session.QueryRows("DESC " + sqlTableName)
	if err != nil {
		return nil, err
	}
	columns := make(map[string]tableColumn, len(rows))
	for _, row := range rows {
		name, _ := rowValue(row, "ColumnName")
		dataType, _ := rowValue(row, "DataType")
		category, _ := rowValue(row, "Category")
		columns[strings.ToLower(name)] = tableColumn{dataType: strings.ToUpper(dataType), category: strings.ToUpper(category)}
	}
	return columns, nil
}

func (w *tableWriter) checkColumns(columns map[string]tableColumn) error {
	expected := []struct {
		name     string
		dataType string
		category string
	}{
		{namespaceColumn, "STRING", "TAG"},
		{deviceColumn, "STRING", "TAG"},
		{valueColumn, w.valueType.sqlType, "FIELD"},
	}
	for _, want := range expected {
		got, ok := columns[want.name]
		if !ok {
			return permanent("iotdb table %s has no %q column, expected %s %s", w.sqlTableName, want.name, want.dataType, want.category)
		}
		if got.dataType != want.dataType || got.category != want.category {
			return permanent("iotdb table %s column %q is %s %s, but the device property %s/%s/%s requires %s %s",
				w.sqlTableName, want.name, got.dataType, got.category, w.namespace, w.device, w.tableName, want.dataType, want.category)
		}
	}
	return nil
}

func (w *tableWriter) Write(data *common.DataModel) error {
	if data == nil {
		return errors.New("device data is nil")
	}
	value, err := w.valueType.parseValue(data.Value)
	if err != nil {
		return err
	}
	timestamp, err := timestampForPrecision(data.TimeStamp, w.pool.timestampPrecision())
	if err != nil {
		return err
	}
	tablet, err := client.NewRelationalTablet(
		w.tableName,
		[]*client.MeasurementSchema{
			{Measurement: namespaceColumn, DataType: client.STRING},
			{Measurement: deviceColumn, DataType: client.STRING},
			{Measurement: valueColumn, DataType: w.valueType.clientType},
		},
		[]client.ColumnCategory{client.TAG, client.TAG, client.FIELD},
		1,
	)
	if err != nil {
		return fmt.Errorf("create iotdb tablet: %w", err)
	}
	if err := tablet.SetTimestampAt(timestamp, 0); err != nil {
		return fmt.Errorf("set iotdb timestamp: %w", err)
	}
	for column, v := range []interface{}{w.namespace, w.device, value} {
		if err := tablet.SetValueAt(v, column, 0); err != nil {
			return fmt.Errorf("set iotdb value: %w", err)
		}
	}
	tablet.RowSize = 1
	if err := w.pool.withSession(func(session iotdbSession) error {
		return session.Insert(tablet)
	}); err != nil {
		return fmt.Errorf("insert iotdb table %s: %w", w.sqlTableName, err)
	}
	return nil
}
