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
	"sync"
	"time"

	"github.com/apache/iotdb-client-go/v2/client"
	"k8s.io/klog/v2"
)

const (
	defaultPoolSize   = 4
	minReconnectDelay = time.Second
	maxReconnectDelay = 30 * time.Second
	// defaultCallTimeout bounds every call on a session. The Go client only
	// has a connect timeout, so a call on a connection that was dropped
	// silently, for example by a NAT or a firewall, would never return.
	defaultCallTimeout = 10 * time.Second
)

// errCallTimeout reports that a call on a session did not return in time.
var errCallTimeout = errors.New("iotdb call did not return")

// callWithTimeout runs fn on session and gives up after timeout. A call that
// times out keeps running in the background and the session is closed once it
// returns, so the caller must not use the session again.
func callWithTimeout(session iotdbSession, timeout time.Duration, fn func(iotdbSession) error) error {
	done := make(chan error, 1)
	go func() { done <- fn(session) }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		go func() {
			<-done
			_ = session.Close()
		}()
		return fmt.Errorf("%w within %s", errCallTimeout, timeout)
	}
}

// iotdbSession is the subset of the IoTDB client used by the writers. Table
// sessions only implement Insert and tree sessions only implement InsertRecord.
type iotdbSession interface {
	Insert(tablet *client.Tablet) error
	InsertRecord(deviceID string, measurements []string, dataTypes []client.TSDataType, values []interface{}, timestamp int64) error
	ExecuteNonQueryStatement(sql string) error
	QueryRows(sql string) ([]map[string]string, error)
	Close() error
}

// openSessionFunc opens a new IoTDB session for the given configuration. It is
// a variable so tests can replace it.
var openSessionFunc = openSession

// permanentError marks errors that will not go away by reconnecting, such as a
// schema that does not match the device configuration.
type permanentError struct {
	err error
}

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

func permanent(format string, args ...interface{}) error {
	return &permanentError{err: fmt.Errorf(format, args...)}
}

// connectError reports that no session could be opened to the IoTDB server.
type connectError struct {
	err error
}

func (e *connectError) Error() string { return e.err.Error() }
func (e *connectError) Unwrap() error { return e.err }

// needsReconnect reports whether err indicates that the session is no longer
// usable and must be rebuilt. Server-side execution errors are kept as they
// are, except the ones caused by a session that lost its state after the
// server restarted. The client reconnects internally after a broken
// connection, but the new session does not restore the database or the SQL
// dialect.
func needsReconnect(err error) bool {
	if err == nil {
		return false
	}
	var permErr *permanentError
	if errors.As(err, &permErr) {
		return false
	}
	var execErr *client.ExecutionError
	if errors.As(err, &execErr) {
		switch execErr.Code {
		case client.NotLogin:
			return true
		case client.SqlParseError:
			// The statements issued by the writers are always valid. A parse
			// error means the client reconnected internally without restoring
			// the SQL dialect of the session.
			return true
		case client.SemanticError:
			return strings.Contains(strings.ToLower(execErr.Message), "database is not specified")
		default:
			return false
		}
	}
	var batchErr *client.BatchError
	return !errors.As(err, &batchErr)
}

// isRetryable reports whether a failed initialization can be retried later.
func isRetryable(err error) bool {
	var connErr *connectError
	return errors.As(err, &connErr) || errors.Is(err, errCallTimeout) || needsReconnect(err)
}

type poolKey struct {
	addr     string
	database string
	userName string
	model    string
}

func newPoolKey(c *IoTDBClientConfig) poolKey {
	return poolKey{addr: c.Addr, database: c.Database, userName: c.UserName, model: c.Model}
}

type pooledSession struct {
	session iotdbSession
}

// sessionPool shares IoTDB sessions between all device properties that use the
// same addr, database, user and model. Sessions are opened lazily, rebuilt when
// they become unusable, and reconnects back off exponentially while the server
// is unreachable.
type sessionPool struct {
	key    poolKey
	config IoTDBClientConfig
	now    func() time.Time

	slots chan struct{}

	mu          sync.Mutex
	idle        []*pooledSession
	refs        int
	closed      bool
	precision   int
	failures    int
	nextAttempt time.Time
	lastErr     error
	open        func(*IoTDBClientConfig) (iotdbSession, error)
	callTimeout time.Duration
}

var (
	poolsMu    sync.Mutex
	pools      = map[poolKey]*sessionPool{}
	properties = map[string]*propertyRef{}
)

type propertyRef struct {
	name string
	refs int
}

func newSessionPool(config IoTDBClientConfig, size int) *sessionPool {
	if size <= 0 {
		size = defaultPoolSize
	}
	p := &sessionPool{
		key:    newPoolKey(&config),
		config: config,
		now:    time.Now,
		slots:  make(chan struct{}, size),
		open:   openSessionFunc,

		callTimeout: defaultCallTimeout,
	}
	for i := 0; i < size; i++ {
		p.idle = append(p.idle, &pooledSession{})
	}
	return p
}

// acquirePool returns the shared pool for the configuration and increments its
// reference count. Each successful call must be paired with release.
func acquirePool(config *IoTDBClientConfig) *sessionPool {
	key := newPoolKey(config)
	poolsMu.Lock()
	defer poolsMu.Unlock()
	p, ok := pools[key]
	if !ok {
		p = newSessionPool(*config, defaultPoolSize)
		pools[key] = p
	}
	p.mu.Lock()
	p.refs++
	p.mu.Unlock()
	return p
}

// release decrements the reference count and closes all sessions when the last
// user is gone.
func (p *sessionPool) release() error {
	poolsMu.Lock()
	p.mu.Lock()
	p.refs--
	if p.refs > 0 {
		p.mu.Unlock()
		poolsMu.Unlock()
		return nil
	}
	if pools[p.key] == p {
		delete(pools, p.key)
	}
	p.closed = true
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	poolsMu.Unlock()

	var errs []error
	for _, ps := range idle {
		if ps.session != nil {
			if err := ps.session.Close(); err != nil {
				errs = append(errs, err)
			}
			ps.session = nil
		}
	}
	return errors.Join(errs...)
}

// registerProperty records a table model property and rejects another property
// of the same device whose name only differs in letter case, because IoTDB
// stores both in the same lower-case table.
func registerProperty(config *IoTDBClientConfig, namespace, device, property string) error {
	key := strings.Join([]string{config.Addr, config.Database, namespace, device, strings.ToLower(property)}, "\x00")
	poolsMu.Lock()
	defer poolsMu.Unlock()
	if ref, ok := properties[key]; ok {
		if ref.name != property {
			return permanent("iotdb property %q of device %s/%s conflicts with property %q: table names are case-insensitive", property, namespace, device, ref.name)
		}
		ref.refs++
		return nil
	}
	properties[key] = &propertyRef{name: property, refs: 1}
	return nil
}

func unregisterProperty(config *IoTDBClientConfig, namespace, device, property string) {
	key := strings.Join([]string{config.Addr, config.Database, namespace, device, strings.ToLower(property)}, "\x00")
	poolsMu.Lock()
	defer poolsMu.Unlock()
	if ref, ok := properties[key]; ok && ref.name == property {
		ref.refs--
		if ref.refs <= 0 {
			delete(properties, key)
		}
	}
}

func (p *sessionPool) take() (*pooledSession, error) {
	p.slots <- struct{}{}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.idle) == 0 {
		<-p.slots
		return nil, errors.New("iotdb session pool is closed")
	}
	ps := p.idle[len(p.idle)-1]
	p.idle = p.idle[:len(p.idle)-1]
	return ps, nil
}

func (p *sessionPool) put(ps *pooledSession) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		if ps.session != nil {
			_ = ps.session.Close()
			ps.session = nil
		}
	} else {
		p.idle = append(p.idle, ps)
		p.mu.Unlock()
	}
	<-p.slots
}

func reconnectDelay(failures int) time.Duration {
	delay := minReconnectDelay
	for i := 1; i < failures; i++ {
		delay *= 2
		if delay >= maxReconnectDelay {
			return maxReconnectDelay
		}
	}
	return delay
}

// openWithTimeout opens a new session and gives up after the call timeout. The
// client's connect timeout only covers the TCP connection, so a server (or a
// proxy in front of it) that accepts the connection but never answers the
// login request would otherwise block forever. A session that opens after the
// timeout is closed.
func (p *sessionPool) openWithTimeout() (iotdbSession, error) {
	type result struct {
		session iotdbSession
		err     error
	}
	done := make(chan result, 1)
	go func() {
		session, err := p.open(&p.config)
		done <- result{session: session, err: err}
	}()
	timer := time.NewTimer(p.callTimeout)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.session, r.err
	case <-timer.C:
		go func() {
			r := <-done
			if r.err == nil && r.session != nil {
				_ = r.session.Close()
			}
		}()
		return nil, fmt.Errorf("open session: %w within %s", errCallTimeout, p.callTimeout)
	}
}

// connect opens a new session, honoring the reconnect backoff. The server
// timestamp precision is detected on the first successful connection.
func (p *sessionPool) connect() (iotdbSession, error) {
	p.mu.Lock()
	if now := p.now(); now.Before(p.nextAttempt) {
		err := &connectError{err: fmt.Errorf("iotdb is unavailable, next reconnect in %s: %w", p.nextAttempt.Sub(now).Round(time.Millisecond), p.lastErr)}
		p.mu.Unlock()
		return nil, err
	}
	needPrecision := p.precision == 0
	p.mu.Unlock()

	session, err := p.openWithTimeout()
	precision := 0
	if err == nil && needPrecision {
		err = callWithTimeout(session, p.callTimeout, func(s iotdbSession) error {
			var detectErr error
			precision, detectErr = detectTimestampPrecision(s)
			return detectErr
		})
		if err != nil {
			if !errors.Is(err, errCallTimeout) {
				_ = session.Close()
			}
			session = nil
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.failures++
		p.lastErr = err
		p.nextAttempt = p.now().Add(reconnectDelay(p.failures))
		return nil, &connectError{err: fmt.Errorf("connect to iotdb failed: %w", err)}
	}
	p.failures = 0
	p.lastErr = nil
	p.nextAttempt = time.Time{}
	if precision != 0 {
		p.precision = precision
	}
	return session, nil
}

// withSession runs fn on a pooled session. If fn fails because the session is
// no longer usable, the session is closed and fn is retried once on a newly
// opened session. If fn does not return within the call timeout, the session
// is dropped and the error is returned without a retry, because the server
// may still apply the call. The next call opens a new session.
func (p *sessionPool) withSession(fn func(iotdbSession) error) error {
	ps, err := p.take()
	if err != nil {
		return err
	}
	defer p.put(ps)

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ps.session == nil {
			session, err := p.connect()
			if err != nil {
				if lastErr != nil {
					return fmt.Errorf("%w (reconnect failed: %v)", lastErr, err)
				}
				return err
			}
			ps.session = session
		}
		err := callWithTimeout(ps.session, p.callTimeout, fn)
		if errors.Is(err, errCallTimeout) {
			ps.session = nil
			klog.Warningf("iotdb call to %s did not return within %s, dropping the session", p.config.Addr, p.callTimeout)
			return err
		}
		if err == nil || !needsReconnect(err) {
			return err
		}
		_ = ps.session.Close()
		ps.session = nil
		lastErr = err
	}
	return lastErr
}

func (p *sessionPool) timestampPrecision() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.precision
}

// openSession opens a table or tree session for the configuration.
func openSession(c *IoTDBClientConfig) (iotdbSession, error) {
	host, port, err := splitAddr(c.Addr)
	if err != nil {
		return nil, err
	}
	config := &client.Config{
		Host:     host,
		Port:     port,
		UserName: c.UserName,
		Password: passwordFromEnv(),
		TimeZone: "UTC",
	}
	switch c.Model {
	case modelTable:
		config.Database = c.Database
		session, err := client.NewTableSession(config, false, defaultConnectionTimeout)
		if err != nil {
			return nil, err
		}
		return &tableSessionAdapter{session: session}, nil
	case modelTree:
		session := client.NewSession(config)
		if err := session.Open(false, defaultConnectionTimeout); err != nil {
			return nil, err
		}
		return &treeSessionAdapter{session: &session}, nil
	default:
		return nil, fmt.Errorf("iotdb model %q is not supported", c.Model)
	}
}

type tableSessionAdapter struct {
	session client.ITableSession
}

func (a *tableSessionAdapter) Insert(tablet *client.Tablet) error {
	return a.session.Insert(tablet)
}

func (a *tableSessionAdapter) InsertRecord(string, []string, []client.TSDataType, []interface{}, int64) error {
	return permanent("InsertRecord is not available on a table model session")
}

func (a *tableSessionAdapter) ExecuteNonQueryStatement(sql string) error {
	return a.session.ExecuteNonQueryStatement(sql)
}

func (a *tableSessionAdapter) QueryRows(sql string) ([]map[string]string, error) {
	timeout := int64(defaultQueryTimeoutMs)
	return readRows(a.session.ExecuteQueryStatement(sql, &timeout))
}

func (a *tableSessionAdapter) Close() error {
	return a.session.Close()
}

type treeSessionAdapter struct {
	session *client.Session
}

func (a *treeSessionAdapter) Insert(*client.Tablet) error {
	return permanent("Insert is not available on a tree model session")
}

func (a *treeSessionAdapter) InsertRecord(deviceID string, measurements []string, dataTypes []client.TSDataType, values []interface{}, timestamp int64) error {
	return a.session.InsertRecord(deviceID, measurements, dataTypes, values, timestamp)
}

func (a *treeSessionAdapter) ExecuteNonQueryStatement(sql string) error {
	return a.session.ExecuteNonQueryStatement(sql)
}

func (a *treeSessionAdapter) QueryRows(sql string) ([]map[string]string, error) {
	timeout := int64(defaultQueryTimeoutMs)
	return readRows(a.session.ExecuteQueryStatement(sql, &timeout))
}

func (a *treeSessionAdapter) Close() error {
	return a.session.Close()
}

func readRows(result *client.SessionDataSet, err error) ([]map[string]string, error) {
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = result.Close()
	}()
	columns := result.GetColumnNames()
	var rows []map[string]string
	for {
		ok, err := result.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return rows, nil
		}
		row := make(map[string]string, len(columns))
		for _, column := range columns {
			value, err := result.GetString(column)
			if err != nil {
				return nil, err
			}
			row[column] = value
		}
		rows = append(rows, row)
	}
}

// rowValue returns the value of a column, matching the column name without
// regard to letter case.
func rowValue(row map[string]string, column string) (string, bool) {
	if value, ok := row[column]; ok {
		return value, true
	}
	for name, value := range row {
		if strings.EqualFold(name, column) {
			return value, true
		}
	}
	return "", false
}
