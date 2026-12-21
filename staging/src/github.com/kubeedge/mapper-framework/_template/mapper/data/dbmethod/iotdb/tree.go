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

// treeWriter writes a device property to the time series
// root.<database>.<namespace>.<device>.<property>.
type treeWriter struct {
	pool        *sessionPool
	devicePath  string
	measurement string
	valueType   iotdbValueType
}

func newTreeWriter(pool *sessionPool, database string, data *common.DataModel, dataType string) (*treeWriter, error) {
	if data == nil {
		return nil, errors.New("device data is nil")
	}
	valueType, err := newIoTDBValueType(dataType)
	if err != nil {
		return nil, err
	}
	namespaceNode, err := quotePathNode(data.Namespace)
	if err != nil {
		return nil, err
	}
	deviceNode, err := quotePathNode(data.DeviceName)
	if err != nil {
		return nil, err
	}
	propertyNode, err := quotePathNode(data.PropertyName)
	if err != nil {
		return nil, err
	}
	writer := &treeWriter{
		pool:        pool,
		devicePath:  "root." + database + "." + namespaceNode + "." + deviceNode,
		measurement: propertyNode,
		valueType:   valueType,
	}
	if err := pool.withSession(writer.ensureTimeseries); err != nil {
		return nil, err
	}
	return writer, nil
}

func (w *treeWriter) path() string {
	return w.devicePath + "." + w.measurement
}

// ensureTimeseries creates the time series when it does not exist and verifies
// the data type of an existing one.
func (w *treeWriter) ensureTimeseries(session iotdbSession) error {
	dataType, found, err := w.showTimeseries(session)
	if err != nil {
		return err
	}
	if !found {
		sql := fmt.Sprintf("CREATE TIMESERIES %s WITH DATATYPE=%s, ENCODING=%s", w.path(), w.valueType.sqlType, w.valueType.encoding)
		if err := session.ExecuteNonQueryStatement(sql); err != nil && !isAlreadyExists(err) {
			if needsReconnect(err) {
				return err
			}
			return fmt.Errorf("create iotdb timeseries %s: %w", w.path(), err)
		}
		dataType, found, err = w.showTimeseries(session)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("iotdb timeseries %s was not found after creation", w.path())
		}
	}
	if dataType != w.valueType.sqlType {
		return permanent("iotdb timeseries %s is %s, but the device property requires %s", w.path(), dataType, w.valueType.sqlType)
	}
	return nil
}

func (w *treeWriter) showTimeseries(session iotdbSession) (string, bool, error) {
	rows, err := session.QueryRows("SHOW TIMESERIES " + w.path())
	if err != nil {
		if needsReconnect(err) {
			return "", false, err
		}
		return "", false, fmt.Errorf("show iotdb timeseries %s: %w", w.path(), err)
	}
	if len(rows) == 0 {
		return "", false, nil
	}
	dataType, _ := rowValue(rows[0], "DataType")
	return strings.ToUpper(dataType), true, nil
}

func isAlreadyExists(err error) bool {
	var execErr *client.ExecutionError
	if errors.As(err, &execErr) && execErr.Code == client.TimeseriesAlreadyExist {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "already exist")
}

func (w *treeWriter) Write(data *common.DataModel) error {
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
	if err := w.pool.withSession(func(session iotdbSession) error {
		return session.InsertRecord(
			w.devicePath,
			[]string{w.measurement},
			[]client.TSDataType{w.valueType.clientType},
			[]interface{}{value},
			timestamp,
		)
	}); err != nil {
		return fmt.Errorf("insert iotdb timeseries %s: %w", w.path(), err)
	}
	return nil
}
