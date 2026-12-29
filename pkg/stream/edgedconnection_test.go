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

package stream

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"testing"
	"time"
)

// Serve reads one stop signal and returns. Later signals have no reader, so neither goroutine of a connection may
// wait for one: a stuck receiver stops draining ReadChan, and the tunnel reader then blocks on the full channel.
func TestStopSignalsDoNotBlockAfterServeReturned(t *testing.T) {
	type goroutines struct{ receive, write func() }
	tests := map[string]func(readChan chan *Message, stop chan struct{}) goroutines{
		"exec": func(readChan chan *Message, stop chan struct{}) goroutines {
			con := &EdgedExecConnection{ReadChan: readChan}
			return goroutines{
				receive: func() { con.receiveFromCloudStream(&execMockConn{}, stop) },
				write:   func() { con.write2CloudStream(nil, &execMockConn{}, stop) },
			}
		},
		"attach": func(readChan chan *Message, stop chan struct{}) goroutines {
			con := &EdgedAttachConnection{ReadChan: readChan}
			return goroutines{
				receive: func() { con.receiveFromCloudStream(&execMockConn{}, stop) },
				write:   func() { con.write2CloudStream(nil, &execMockConn{}, stop) },
			}
		},
		"logs": func(readChan chan *Message, stop chan struct{}) goroutines {
			con := &EdgedLogsConnection{ReadChan: readChan}
			return goroutines{
				receive: func() { con.receiveFromCloudStream(stop) },
				write:   func() { con.write2CloudStream(nil, *bufio.NewReader(&bytes.Buffer{}), stop) },
			}
		},
		"metrics": func(readChan chan *Message, stop chan struct{}) goroutines {
			con := &EdgedMetricsConnection{ReadChan: readChan}
			return goroutines{
				receive: func() { con.receiveFromCloudStream(stop) },
				write: func() {
					con.write2CloudStream(nil, &http.Response{Body: io.NopCloser(&bytes.Buffer{})}, stop)
				},
			}
		},
	}
	for name, newGoroutines := range tests {
		t.Run(name, func(t *testing.T) {
			readChan := make(chan *Message, 4)
			for i := 0; i < cap(readChan); i++ {
				readChan <- NewMessage(1, MessageTypeRemoveConnect, nil)
			}
			close(readChan)
			stop := make(chan struct{}, 2)
			g := newGoroutines(readChan, stop)

			done := make(chan struct{})
			go func() {
				defer close(done)
				g.receive()
				g.write()
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("stuck on a stop signal that nobody reads")
			}
			if len(stop) == 0 {
				t.Fatal("no stop signal was sent")
			}
		})
	}
}
