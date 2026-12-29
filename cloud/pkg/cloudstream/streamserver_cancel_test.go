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

package cloudstream

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kubeedge/kubeedge/cloud/pkg/common/client"
	"github.com/kubeedge/kubeedge/pkg/stream"
)

const cancelTestNode = "edge-node"

// A write to a finished response panics differently in HTTP/1.1 and HTTP/2, and clients use both.
var cancelTestCases = []struct {
	name  string
	path  string
	http2 bool
}{
	{"logs over HTTP/1.1", "/containerLogs/default/pod/container?follow=true", false},
	{"logs over HTTP/2", "/containerLogs/default/pod/container?follow=true", true},
	{"metrics over HTTP/1.1", "/metrics", false},
	{"metrics over HTTP/2", "/metrics", true},
}

// newCancelTestServer serves the real routes over TLS, as cloudcore does for kube-apiserver.
// Each handler that returns sends on the channel. wrap may replace the response writer.
func newCancelTestServer(t *testing.T, http2 bool, wrap func(http.ResponseWriter) http.ResponseWriter) (*httptest.Server, *Session, chan struct{}) {
	kubeClient := fake.NewSimpleClientset(&v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "pod"},
		Spec:       v1.PodSpec{NodeName: cancelTestNode},
	})
	patch := gomonkey.ApplyFunc(client.GetKubeClient, func() kubernetes.Interface { return kubeClient })
	t.Cleanup(patch.Reset)

	session := &Session{
		sessionID:     cancelTestNode,
		tunnel:        &MockTunneler{},
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}
	tunnel := &TunnelServer{sessions: map[string]*Session{cancelTestNode: session}}
	streamServer := newStreamServer(tunnel)
	streamServer.installDebugHandler()

	returned := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http2, r.ProtoMajor == 2)
		r.Host = cancelTestNode
		streamServer.container.ServeHTTP(wrap(w), r)
		returned <- struct{}{}
	}))
	server.EnableHTTP2 = http2
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, session, returned
}

// openStream starts a request, waits until the session knows its connection and sends the first data.
func openStream(t *testing.T, server *httptest.Server, session *Session, path string, messageID uint64) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)

	go func() {
		resp, err := server.Client().Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	require.Eventually(t, func() bool {
		session.apiConnlock.RLock()
		defer session.apiConnlock.RUnlock()
		_, ok := session.apiServerConn[messageID]
		return ok
	}, 5*time.Second, time.Millisecond)
	require.NoError(t, session.ProxyTunnelMessageToApiserver(dataMessage(messageID)))
	return cancel
}

func dataMessage(messageID uint64) *stream.Message {
	return stream.NewMessage(messageID, stream.MessageTypeData, []byte("line\n"))
}

// The edge keeps sending data for a while after the client has gone. A write to the finished
// response panics, and that panic closes the tunnel of the whole node.
func TestLateDataAfterClientCancel(t *testing.T) {
	for _, tc := range cancelTestCases {
		t.Run(tc.name, func(t *testing.T) {
			server, session, returned := newCancelTestServer(t, tc.http2, func(w http.ResponseWriter) http.ResponseWriter { return w })
			for id := uint64(1); id <= 50; id++ {
				cancel := openStream(t, server, session, tc.path, id)

				stop := make(chan struct{})
				panicked := make(chan any, 1)
				go func() {
					defer func() { panicked <- recover() }()
					for {
						select {
						case <-stop:
							return
						default:
							_ = session.ProxyTunnelMessageToApiserver(dataMessage(id))
						}
					}
				}()

				cancel()
				<-returned
				time.Sleep(2 * time.Millisecond)
				close(stop)
				require.Nil(t, <-panicked, "client %d", id)
				require.NotPanics(t, func() {
					assert.ErrorContains(t, session.ProxyTunnelMessageToApiserver(dataMessage(id)),
						fmt.Sprintf("can not find apiServer connection id %d", id))
				})
			}
		})
	}
}

// blockingWriter holds every write after the first one until release is closed.
type blockingWriter struct {
	http.ResponseWriter
	writes  int
	entered chan struct{}
	release chan struct{}
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > 1 {
		close(w.entered)
		<-w.release
	}
	return w.ResponseWriter.Write(p)
}

func (w *blockingWriter) Flush() {
	w.ResponseWriter.(http.Flusher).Flush()
}

// Deleting the connection stops only new writes, so the handler also has to wait for a write that has started.
func TestHandlerWaitsForRunningWrite(t *testing.T) {
	for _, tc := range cancelTestCases {
		t.Run(tc.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			server, session, returned := newCancelTestServer(t, tc.http2, func(w http.ResponseWriter) http.ResponseWriter {
				return &blockingWriter{ResponseWriter: w, entered: entered, release: release}
			})
			cancel := openStream(t, server, session, tc.path, 1)

			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_ = session.ProxyTunnelMessageToApiserver(dataMessage(1))
			}()
			<-entered
			cancel()

			early := false
			select {
			case <-returned:
				early = true
			case <-time.After(200 * time.Millisecond):
			}
			close(release)
			require.Nil(t, <-panicked)
			require.False(t, early, "the handler returned while a write to its response was running")
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("the handler did not return after the write ended")
			}
		})
	}
}
