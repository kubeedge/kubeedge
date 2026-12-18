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
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emicklei/go-restful"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubeedge/kubeedge/pkg/stream"
	"github.com/kubeedge/kubeedge/pkg/stream/flushwriter"
)

func TestGetMetricsDeletesConnectionOnRequestCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil).WithContext(ctx)
	req.Host = "edge-node"
	resp := httptest.NewRecorder()

	tunnel := &TunnelServer{
		sessions: make(map[string]*Session),
	}
	mockTunneler := &MockTunneler{}
	session := &Session{
		sessionID:     "edge-node",
		tunnel:        mockTunneler,
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}
	tunnel.addSession("edge-node", session)

	streamServer := &StreamServer{
		tunnel: tunnel,
	}

	streamServer.getMetrics(restful.NewRequest(req), restful.NewResponse(resp))

	assert.Equal(t, http.StatusOK, resp.Code)
	require.NotNil(t, mockTunneler.lastMessage)
	assert.Equal(t, stream.MessageTypeRemoveConnect, mockTunneler.lastMessage.MessageType)
	assert.Empty(t, session.apiServerConn)
}

type blockingHTTPResponseWriter struct {
	http.ResponseWriter
	writes  atomic.Int32
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingHTTPResponseWriter) Write(p []byte) (int, error) {
	if w.writes.Add(1) == 2 {
		w.once.Do(func() { close(w.entered) })
		<-w.release
	}
	return w.ResponseWriter.Write(p)
}

func (w *blockingHTTPResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

type safeTunneler struct {
	mu sync.Mutex
}

func (s *safeTunneler) WriteMessage(_ *stream.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return nil
}

func (s *safeTunneler) WriteControl(_ int, _ []byte, _ time.Time) error { return nil }
func (s *safeTunneler) Close() error                                    { return nil }
func (s *safeTunneler) NextReader() (int, io.Reader, error)             { return 0, nil, io.EOF }

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443}
}

func (l *pipeListener) dial() (net.Conn, error) {
	clientConn, serverConn := net.Pipe()
	select {
	case l.conns <- serverConn:
		return clientConn, nil
	case <-l.closed:
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, net.ErrClosed
	}
}

func newHTTPStreamTestServer(t *testing.T, http2 bool, wrap func(http.ResponseWriter) http.ResponseWriter) (*httptest.Server, *Session, <-chan struct{}) {
	t.Helper()

	session := &Session{
		sessionID:     "edge-node",
		tunnel:        &safeTunneler{},
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}
	tunnel := &TunnelServer{sessions: map[string]*Session{"edge-node": session}}
	streamServer := newStreamServer(tunnel)
	streamServer.installDebugHandler()

	// Serve /logs directly via ContainerLogsConnection so HTTP response tests
	// run without requiring gomonkey or disabled inlining flags.
	logsWS := new(restful.WebService)
	logsWS.Path("/testlogs")
	logsWS.Route(logsWS.GET("").To(func(r *restful.Request, w *restful.Response) {
		w.Header().Set("Transfer-Encoding", "chunked")
		w.WriteHeader(http.StatusOK)
		logConn, err := session.AddAPIServerConnection(streamServer, &ContainerLogsConnection{
			r:            r,
			flush:        flushwriter.Wrap(w.ResponseWriter),
			session:      session,
			ctx:          r.Request.Context(),
			edgePeerStop: make(chan struct{}, 2),
			closeChan:    make(chan bool),
		})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer session.DeleteAPIServerConnection(logConn)
		_ = logConn.Serve()
	}))
	streamServer.container.Add(logsWS)

	ln := newPipeListener()
	returned := make(chan struct{}, 64)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http2, r.ProtoMajor == 2)
		r.Host = "edge-node"
		rw := w
		if wrap != nil {
			rw = wrap(w)
		}
		streamServer.container.ServeHTTP(rw, r)
		returned <- struct{}{}
	}))
	_ = server.Listener.Close()
	server.Listener = ln
	server.EnableHTTP2 = http2
	server.StartTLS()
	server.Client().Transport.(*http.Transport).DialContext = func(_ context.Context, _, _ string) (net.Conn, error) {
		return ln.dial()
	}
	t.Cleanup(server.Close)
	return server, session, returned
}

func openHTTPStream(t *testing.T, server *httptest.Server, session *Session, path string, messageID uint64) context.CancelFunc {
	t.Helper()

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

	require.NoError(t, session.ProxyTunnelMessageToApiserver(stream.NewMessage(messageID, stream.MessageTypeData, []byte("line\n"))))
	return cancel
}

func TestHTTPStreamHandlerWaitsForRunningWrite(t *testing.T) {
	cases := []struct {
		name  string
		path  string
		http2 bool
	}{
		{"metrics over HTTP/1.1", "/metrics", false},
		{"metrics over HTTP/2", "/metrics", true},
		{"logs over HTTP/1.1", "/testlogs", false},
		{"logs over HTTP/2", "/testlogs", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			server, session, returned := newHTTPStreamTestServer(t, tc.http2, func(w http.ResponseWriter) http.ResponseWriter {
				return &blockingHTTPResponseWriter{
					ResponseWriter: w,
					entered:        entered,
					release:        release,
				}
			})

			cancel := openHTTPStream(t, server, session, tc.path, 1)

			panicked := make(chan any, 1)
			go func() {
				defer func() { panicked <- recover() }()
				_ = session.ProxyTunnelMessageToApiserver(stream.NewMessage(1, stream.MessageTypeData, []byte("line\n")))
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for ResponseWriter write to start")
			}

			cancel()

			select {
			case <-returned:
				close(release)
				t.Fatal("HTTP handler returned while WriteToAPIServer was still running")
			case <-time.After(150 * time.Millisecond):
			}

			close(release)
			require.Nil(t, <-panicked)

			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("HTTP handler did not return after blocked write finished")
			}
		})
	}
}

func TestHTTPStreamLateDataDoesNotPanicAfterClientCancel(t *testing.T) {
	cases := []struct {
		name  string
		path  string
		http2 bool
	}{
		{"metrics over HTTP/1.1", "/metrics", false},
		{"metrics over HTTP/2", "/metrics", true},
		{"logs over HTTP/1.1", "/testlogs", false},
		{"logs over HTTP/2", "/testlogs", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, session, returned := newHTTPStreamTestServer(t, tc.http2, nil)
			for id := uint64(1); id <= 25; id++ {
				cancel := openHTTPStream(t, server, session, tc.path, id)

				stop := make(chan struct{})
				panicked := make(chan any, 1)
				go func() {
					defer func() { panicked <- recover() }()
					msg := stream.NewMessage(id, stream.MessageTypeData, []byte("line\n"))
					for {
						select {
						case <-stop:
							return
						default:
							_ = session.ProxyTunnelMessageToApiserver(msg)
						}
					}
				}()

				cancel()
				<-returned
				time.Sleep(2 * time.Millisecond)
				close(stop)
				require.Nil(t, <-panicked, "client %d panicked during late write", id)
				require.NotPanics(t, func() {
					err := session.ProxyTunnelMessageToApiserver(stream.NewMessage(id, stream.MessageTypeData, []byte("line\n")))
					assert.Error(t, err)
				})
			}
		})
	}
}
