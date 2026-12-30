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
	"sync"
	"testing"
	"time"
)

const testCallTimeout = 50 * time.Millisecond

// TestPoolDropsSessionOnCallTimeout simulates a connection that is dropped
// silently: the insert never returns. The write must fail within the call
// timeout, free its pool slot, and the next write must use a new session.
func TestPoolDropsSessionOnCallTimeout(t *testing.T) {
	for _, model := range []string{modelTable, modelTree} {
		t.Run(model, func(t *testing.T) {
			server := newFakeServer()
			pool := newTestPool(server, model)
			pool.callTimeout = testCallTimeout
			data := newTestData()
			var write func() error
			if model == modelTable {
				writer, err := newTableWriter(pool, "kubeedge", data, "double")
				if err != nil {
					t.Fatalf("newTableWriter() error = %v", err)
				}
				write = func() error { return writer.Write(data) }
			} else {
				writer, err := newTreeWriter(pool, "kubeedge", data, "double")
				if err != nil {
					t.Fatalf("newTreeWriter() error = %v", err)
				}
				write = func() error { return writer.Write(data) }
			}

			block := make(chan struct{})
			server.mu.Lock()
			server.blockInsert = block
			server.mu.Unlock()

			// More hung writes than pool slots: each one must give its slot
			// back instead of blocking the writes behind it.
			for i := 0; i < 3; i++ {
				start := time.Now()
				err := write()
				if !errors.Is(err, errCallTimeout) {
					t.Fatalf("hung Write() #%d error = %v, want errCallTimeout", i, err)
				}
				if !isRetryable(err) {
					t.Errorf("isRetryable(%v) = false, want true", err)
				}
				if elapsed := time.Since(start); elapsed > 10*testCallTimeout {
					t.Errorf("hung Write() #%d took %s", i, elapsed)
				}
			}

			server.mu.Lock()
			server.blockInsert = nil
			opened := server.opened
			server.mu.Unlock()
			if err := write(); err != nil {
				t.Fatalf("Write() after timeouts error = %v", err)
			}
			server.mu.Lock()
			reopened := server.opened
			sessions := append([]*fakeSession(nil), server.sessions...)
			server.mu.Unlock()
			if reopened != opened+1 {
				t.Errorf("opened = %d, want %d (a new session after the timeouts)", reopened, opened+1)
			}

			// Once the hung calls return, their sessions are closed.
			close(block)
			deadline := time.Now().Add(2 * time.Second)
			for _, s := range sessions[:len(sessions)-1] {
				for !s.isClosed() {
					if time.Now().After(deadline) {
						t.Fatalf("session of a timed out call was not closed")
					}
					time.Sleep(time.Millisecond)
				}
			}
			if sessions[len(sessions)-1].isClosed() {
				t.Errorf("the healthy session was closed")
			}
		})
	}
}

func TestCallWithTimeoutReturnsResult(t *testing.T) {
	session := &fakeSession{server: newFakeServer()}
	want := errors.New("server error")
	if err := callWithTimeout(session, time.Second, func(iotdbSession) error { return want }); err != want {
		t.Errorf("callWithTimeout() error = %v, want %v", err, want)
	}
	if session.isClosed() {
		t.Errorf("session closed after a call that returned in time")
	}
}

// TestPoolTimesOutOpeningSession simulates a server that accepts connections
// but never answers the login request. Calls must fail within the timeout,
// release their pool slots, and a session that opens late must be closed.
func TestPoolTimesOutOpeningSession(t *testing.T) {
	for _, model := range []string{modelTable, modelTree} {
		t.Run(model, func(t *testing.T) {
			server := newFakeServer()
			pool := newTestPool(server, model)
			pool.callTimeout = testCallTimeout

			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseOpen := func() {
				releaseOnce.Do(func() { close(release) })
			}
			defer releaseOpen()

			var mu sync.Mutex
			var opened []*fakeSession
			pool.open = func(*IoTDBClientConfig) (iotdbSession, error) {
				<-release
				session := &fakeSession{server: server}
				mu.Lock()
				opened = append(opened, session)
				mu.Unlock()
				return session, nil
			}

			// More calls than pool slots: every call must return instead of
			// leaving the slots occupied by a hung open.
			const calls = 3
			results := make(chan error, calls)
			for i := 0; i < calls; i++ {
				go func() {
					results <- pool.withSession(func(iotdbSession) error { return nil })
				}()
			}
			timeoutSeen := false
			deadline := time.After(2 * time.Second)
			for i := 0; i < calls; i++ {
				select {
				case err := <-results:
					if err == nil {
						t.Fatalf("withSession() while open hangs error = nil, want error")
					}
					if errors.Is(err, errCallTimeout) {
						timeoutSeen = true
					}
					if !isRetryable(err) {
						t.Errorf("isRetryable(%v) = false, want true", err)
					}
				case <-deadline:
					t.Fatal("withSession() did not return when opening a session hung")
				}
			}
			if !timeoutSeen {
				t.Fatalf("no call reported errCallTimeout")
			}

			releaseOpen()
			waitDeadline := time.Now().Add(2 * time.Second)
			for {
				mu.Lock()
				sessions := append([]*fakeSession(nil), opened...)
				mu.Unlock()
				if len(sessions) > 0 {
					allClosed := true
					for _, session := range sessions {
						if !session.isClosed() {
							allClosed = false
							break
						}
					}
					if allClosed {
						break
					}
				}
				if time.Now().After(waitDeadline) {
					t.Fatalf("sessions returned after the open timeout were not closed")
				}
				time.Sleep(time.Millisecond)
			}

			// The slots were released: a working open must succeed after the
			// reconnect backoff is reset.
			pool.mu.Lock()
			pool.nextAttempt = time.Time{}
			pool.failures = 0
			pool.mu.Unlock()
			pool.open = server.open
			if err := pool.withSession(func(iotdbSession) error { return nil }); err != nil {
				t.Fatalf("withSession() after the open timeout error = %v", err)
			}
		})
	}
}
