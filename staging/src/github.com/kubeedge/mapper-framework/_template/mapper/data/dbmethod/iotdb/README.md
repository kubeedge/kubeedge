# IoTDB database push method

The mapper template can push device property samples to Apache IoTDB 2.x through the `iotdb` database method. Both the Table model and the Tree model are supported.

## Device configuration

Configure `pushMethod.dbMethod.iotdb` on a device property:

```yaml
spec:
  properties:
    - name: temperature
      pushMethod:
        dbMethod:
          iotdb:
            iotdbClientConfig:
              addr: 127.0.0.1:6667
              database: kubeedge
              userName: root
              model: table # table (default) or tree
```

The password is read from the mapper container environment variable `IOTDB_PASSWORD`, falling back to `PASSWORD`.

The configured database must already exist, and the configured user must be allowed to create tables or time series and write data.

## Data mapping

### Table model

Each device property is written to a table named after the property, in the configured database:

```sql
CREATE TABLE IF NOT EXISTS kubeedge."temperature" (
  "namespace" STRING TAG,
  "device"    STRING TAG,
  "value"     DOUBLE FIELD
)
```

- The namespace and the device name are TAG columns, so every device reporting the same property has its own series in the same table, and devices never share data because of their names.
- IoTDB table names are case-insensitive. The table name is the lower-cased property name, quoted, so property names may contain characters such as `-` or `.`.
- All devices that report a property into the same database must use the same data type for it. Two properties of one device whose names only differ in letter case (for example `Temperature` and `temperature`) map to the same table; the second one is rejected when the mapper starts.

Query example:

```sql
SELECT time, value FROM kubeedge."temperature" WHERE "namespace" = 'default' AND "device" = 'thermometer-01'
```

### Tree model

Each device property is written to the time series `root.<database>.<namespace>.<device>.<property>`. Path nodes are quoted with backticks, so names may contain characters such as `-` or `.`. IoTDB does not accept `time` as a path node, so a property named `time` cannot be written in the tree model; the handler logs the error and does not start for that property. Use the table model or rename the property.

### Data types

Device property types are mapped as follows:

| Property type | IoTDB type |
| --- | --- |
| `int`, `integer` | `INT64` |
| `float` | `FLOAT` |
| `double` | `DOUBLE` |
| `boolean`, `bool` | `BOOLEAN` |
| `string`, `text`, empty | `STRING` |

When the table or time series already exists, its type is read at start-up (`DESC` for tables, `SHOW TIMESERIES` for time series). If it does not match the configured type, or an existing table does not have the `namespace`/`device` TAG and `value` FIELD columns, the handler logs an error naming the expected and the actual type and does not start for that property.

### Value conversion

Each sample is converted from the mapper string value before it is written. A sample that cannot be converted is logged and skipped; the following samples are still written.

- `int`: base-10 integer in the signed 64-bit range. Empty strings, decimals and values outside the INT64 range (for example a `uint64` above 9223372036854775807) are rejected.
- `float`: decimal or scientific notation that fits FLOAT. Values above the FLOAT range, non-zero values that would round to zero, `NaN` and `Inf` are rejected.
- `double`: as `float` with the DOUBLE range.
- `boolean`: `1`, `t`, `T`, `TRUE`, `true`, `True` are true; `0`, `f`, `F`, `FALSE`, `false`, `False` are false. Other values, including the empty string, are rejected.
- `string`: written as is. An empty value is written as an empty string.

### Timestamps

The writer uses the mapper timestamp (milliseconds) and detects the timestamp precision of the IoTDB server to scale the value before writing.

## Connections and recovery

- Device properties that use the same `addr`, `database`, `userName` and `model` share a small pool of sessions. The sessions are closed when the last device property using them stops.
- If a write fails because the connection was lost or the server restarted, the session is closed and the write is retried once on a new session. While the server is unreachable, reconnects back off from 1 second up to 30 seconds, and samples taken in that period are logged as failed rather than buffered.
- Every operation that waits for IoTDB, including opening a session, is limited to 10 seconds. If a call on an established session does not return in time, for example because a NAT or a firewall dropped the connection without closing it, the sample is logged as failed, the session is dropped, and the next sample opens a new session. If opening a session does not return in time, the attempt fails and the normal reconnect backoff applies; the late session is closed when it eventually opens. A timed out sample is not retried, because the server may still have written it.
- If IoTDB is unreachable when the mapper starts, initialization is retried with the same backoff; configuration and schema errors stop the handler for that property.
