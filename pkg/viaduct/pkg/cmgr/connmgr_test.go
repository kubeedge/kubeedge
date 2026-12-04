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

package cmgr

import (
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"

	"github.com/kubeedge/kubeedge/pkg/viaduct/pkg/conn"
	mockconn "github.com/kubeedge/kubeedge/pkg/viaduct/pkg/conn/testing"
)

// newConn returns a mock connection whose remote address is ip:port, which
// is the key the default key function uses.
func newConn(ctrl *gomock.Controller, ip string, port int) *mockconn.MockConnection {
	c := mockconn.NewMockConnection(ctrl)
	c.EXPECT().RemoteAddr().Return(&net.TCPAddr{IP: net.ParseIP(ip), Port: port}).AnyTimes()
	return c
}

func TestNewManager(t *testing.T) {
	cases := []struct {
		name    string
		connKey ConnKey
		// expect records the mock call the key function must make.
		expect  func(c *mockconn.MockConnection)
		wantKey string
	}{
		{
			name:    "nil key func uses the remote address",
			connKey: nil,
			expect: func(c *mockconn.MockConnection) {
				c.EXPECT().RemoteAddr().Return(&net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 10000})
			},
			wantKey: "10.0.0.1:10000",
		},
		{
			name: "custom key func is used instead of the default",
			connKey: func(c conn.Connection) string {
				return c.ConnectionState().Headers.Get("node_id")
			},
			expect: func(c *mockconn.MockConnection) {
				headers := http.Header{}
				headers.Set("node_id", "node-1")
				c.EXPECT().ConnectionState().Return(conn.ConnectionState{Headers: headers})
			},
			wantKey: "node-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// gomock fails the test on any call not set up in expect, so this
			// also checks that only the chosen key function runs.
			c := mockconn.NewMockConnection(gomock.NewController(t))
			tc.expect(c)

			mgr := NewManager(tc.connKey)
			mgr.AddConnection(c)

			got, ok := mgr.GetConnection(tc.wantKey)
			assert.True(t, ok)
			assert.Same(t, c, got)
		})
	}
}

func TestAddGetDelConnection(t *testing.T) {
	type conns struct{ a, b, aAgain *mockconn.MockConnection }

	cases := []struct {
		name     string
		setup    func(mgr *ConnectionManager, c conns)
		key      string
		want     func(c conns) conn.Connection
		wantFind bool
	}{
		{
			name:  "empty manager finds nothing",
			setup: func(*ConnectionManager, conns) {},
			key:   "10.0.0.1:10000",
		},
		{
			name:     "added connection is found by its key",
			setup:    func(mgr *ConnectionManager, c conns) { mgr.AddConnection(c.a) },
			key:      "10.0.0.1:10000",
			want:     func(c conns) conn.Connection { return c.a },
			wantFind: true,
		},
		{
			name:  "unknown key is not found",
			setup: func(mgr *ConnectionManager, c conns) { mgr.AddConnection(c.a) },
			key:   "10.0.0.2:10000",
		},
		{
			name: "adding a second connection with the same key overwrites the first",
			setup: func(mgr *ConnectionManager, c conns) {
				mgr.AddConnection(c.a)
				mgr.AddConnection(c.aAgain)
			},
			key:      "10.0.0.1:10000",
			want:     func(c conns) conn.Connection { return c.aAgain },
			wantFind: true,
		},
		{
			name: "deleted connection is not found",
			setup: func(mgr *ConnectionManager, c conns) {
				mgr.AddConnection(c.a)
				mgr.DelConnection(c.a)
			},
			key: "10.0.0.1:10000",
		},
		{
			name: "delete keeps other connections",
			setup: func(mgr *ConnectionManager, c conns) {
				mgr.AddConnection(c.a)
				mgr.AddConnection(c.b)
				mgr.DelConnection(c.a)
			},
			key:      "10.0.0.2:10000",
			want:     func(c conns) conn.Connection { return c.b },
			wantFind: true,
		},
		{
			name:  "deleting from an empty manager is a no-op",
			setup: func(mgr *ConnectionManager, c conns) { mgr.DelConnection(c.a) },
			key:   "10.0.0.1:10000",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			c := conns{
				a:      newConn(ctrl, "10.0.0.1", 10000),
				b:      newConn(ctrl, "10.0.0.2", 10000),
				aAgain: newConn(ctrl, "10.0.0.1", 10000),
			}
			mgr := NewManager(nil)
			tc.setup(mgr, c)

			got, ok := mgr.GetConnection(tc.key)
			assert.Equal(t, tc.wantFind, ok)
			if !tc.wantFind {
				assert.Nil(t, got)
				return
			}
			assert.Same(t, tc.want(c), got)
		})
	}
}

func TestRange(t *testing.T) {
	cases := []struct {
		name        string
		numConns    int
		stopAfter   int // the callback returns false on this visit; 0 never stops
		wantVisited int
	}{
		{name: "empty manager never calls f", numConns: 0, wantVisited: 0},
		{name: "visits every connection", numConns: 3, wantVisited: 3},
		{name: "stops when f returns false", numConns: 3, stopAfter: 1, wantVisited: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mgr := NewManager(nil)
			added := map[string]conn.Connection{}
			for i := 0; i < tc.numConns; i++ {
				c := newConn(ctrl, "10.0.0.1", 10000+i)
				mgr.AddConnection(c)
				added[fmt.Sprintf("10.0.0.1:%d", 10000+i)] = c
			}

			visited := 0
			mgr.Range(func(key, value interface{}) bool {
				visited++
				// Each visit must hand back a stored key and its connection.
				assert.Same(t, added[key.(string)], value)
				return visited != tc.stopAfter
			})
			assert.Equal(t, tc.wantVisited, visited)
		})
	}
}

// TestConcurrentAccess runs adds, gets, deletes and ranges from many
// goroutines at once. Run it with -race to catch unsafe access.
func TestConcurrentAccess(t *testing.T) {
	const n = 50
	ctrl := gomock.NewController(t)
	mgr := NewManager(nil)

	connections := make([]*mockconn.MockConnection, n)
	for i := range connections {
		connections[i] = newConn(ctrl, "10.0.0.1", 10000+i)
	}

	var wg sync.WaitGroup
	for i, c := range connections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("10.0.0.1:%d", 10000+i)
			mgr.AddConnection(c)
			got, ok := mgr.GetConnection(key)
			assert.True(t, ok)
			assert.Same(t, c, got)
			mgr.Range(func(_, _ interface{}) bool { return true })
			if i%2 == 0 {
				mgr.DelConnection(c)
			}
		}()
	}
	wg.Wait()

	// Every odd-numbered connection is left and every even one is gone.
	for i, c := range connections {
		got, ok := mgr.GetConnection(fmt.Sprintf("10.0.0.1:%d", 10000+i))
		if i%2 == 0 {
			assert.False(t, ok)
			assert.Nil(t, got)
		} else {
			assert.True(t, ok)
			assert.Same(t, c, got)
		}
	}
}
