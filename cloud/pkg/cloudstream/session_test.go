package cloudstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/emicklei/go-restful"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kubeedge/kubeedge/pkg/stream"
)

// mockTunnel implements stream.SafeWriteTunneler for testing
type mockTunnel struct {
	messageType int
	data        []byte
	closed      bool
	err         error
	readCount   int
	messages    []*struct {
		messageType int
		data        []byte
		err         error
	}
}

func newMockTunnel() *mockTunnel {
	return &mockTunnel{
		messages: make([]*struct {
			messageType int
			data        []byte
			err         error
		}, 0),
	}
}

func (m *mockTunnel) WriteMessage(_ *stream.Message) error {
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockTunnel) WriteControl(_ int, _ []byte, _ time.Time) error {
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockTunnel) Close() error {
	m.closed = true
	return nil
}

func (m *mockTunnel) NextReader() (messageType int, reader io.Reader, err error) {
	if len(m.messages) == 0 {
		return 0, nil, fmt.Errorf("no more messages")
	}

	msg := m.messages[0]
	m.messages = m.messages[1:]

	if msg.err != nil {
		return 0, nil, msg.err
	}

	return msg.messageType, bytes.NewReader(msg.data), nil
}

func (m *mockTunnel) AddMessage(messageType int, data []byte, err error) {
	m.messages = append(m.messages, &struct {
		messageType int
		data        []byte
		err         error
	}{
		messageType: messageType,
		data:        data,
		err:         err,
	})
}

// mockAPIServerConnection implements APIServerConnection for testing
type mockAPIServerConnection struct {
	messageID uint64
	done      bool
	writeErr  error
	writeBuf  []byte
	doneChan  chan struct{}
}

func newMockAPIServerConnection() *mockAPIServerConnection {
	return &mockAPIServerConnection{
		doneChan: make(chan struct{}),
	}
}

func (m *mockAPIServerConnection) SendConnection() (stream.EdgedConnection, error) {
	return nil, nil
}

func (m *mockAPIServerConnection) WriteToTunnel(_ *stream.Message) error {
	return nil
}

func (m *mockAPIServerConnection) WriteToAPIServer(data []byte) (n int, err error) {
	if m.writeErr != nil {
		return 0, m.writeErr
	}
	m.writeBuf = append(m.writeBuf, data...)
	return len(data), nil
}

func (m *mockAPIServerConnection) SetMessageID(id uint64) {
	m.messageID = id
}

func (m *mockAPIServerConnection) GetMessageID() uint64 {
	return m.messageID
}

func (m *mockAPIServerConnection) Serve() error {
	return nil
}

func (m *mockAPIServerConnection) SetEdgePeerDone() {
	m.done = true
	close(m.doneChan)
}

func (m *mockAPIServerConnection) EdgePeerDone() chan struct{} {
	return m.doneChan
}

func (m *mockAPIServerConnection) String() string {
	return fmt.Sprintf("mock connection %d", m.messageID)
}

func TestSession_WriteMessageToTunnel(t *testing.T) {
	mockTun := &mockTunnel{}
	session := &Session{
		sessionID:     "test-session",
		tunnel:        mockTun,
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}

	msg := &stream.Message{
		MessageType: stream.MessageTypeData,
		ConnectID:   1,
		Data:        []byte("test data"),
	}

	err := session.WriteMessageToTunnel(msg)
	assert.NoError(t, err)

	// Test error case
	mockTun.err = fmt.Errorf("write error")
	err = session.WriteMessageToTunnel(msg)
	assert.Error(t, err)
}

func TestSession_Close(t *testing.T) {
	mockTun := &mockTunnel{}
	mockConn1 := newMockAPIServerConnection()
	mockConn2 := newMockAPIServerConnection()

	session := &Session{
		sessionID: "test-session",
		tunnel:    mockTun,
		apiServerConn: map[uint64]APIServerConnection{
			1: mockConn1,
			2: mockConn2,
		},
		apiConnlock: &sync.RWMutex{},
	}

	session.Close()

	assert.True(t, mockTun.closed)
	assert.True(t, mockConn1.done)
	assert.True(t, mockConn2.done)
	assert.True(t, session.tunnelClosed)
}

func TestSession_ProxyTunnelMessageToApiserver(t *testing.T) {
	tests := []struct {
		name        string
		message     *stream.Message
		setupMock   func() (*Session, *mockAPIServerConnection)
		expectError bool
	}{
		{
			name: "valid data message",
			message: &stream.Message{
				MessageType: stream.MessageTypeData,
				ConnectID:   1,
				Data:        []byte("test data"),
			},
			setupMock: func() (*Session, *mockAPIServerConnection) {
				mockConn := newMockAPIServerConnection()
				session := &Session{
					sessionID: "test-session",
					apiServerConn: map[uint64]APIServerConnection{
						1: mockConn,
					},
					apiConnlock: &sync.RWMutex{},
				}
				return session, mockConn
			},
			expectError: false,
		},
		{
			name: "connection not found",
			message: &stream.Message{
				MessageType: stream.MessageTypeData,
				ConnectID:   2,
				Data:        []byte("test data"),
			},
			setupMock: func() (*Session, *mockAPIServerConnection) {
				mockConn := newMockAPIServerConnection()
				session := &Session{
					sessionID: "test-session",
					apiServerConn: map[uint64]APIServerConnection{
						1: mockConn,
					},
					apiConnlock: &sync.RWMutex{},
				}
				return session, mockConn
			},
			expectError: true,
		},
		{
			name: "remove connection message",
			message: &stream.Message{
				MessageType: stream.MessageTypeRemoveConnect,
				ConnectID:   1,
			},
			setupMock: func() (*Session, *mockAPIServerConnection) {
				mockConn := newMockAPIServerConnection()
				session := &Session{
					sessionID: "test-session",
					apiServerConn: map[uint64]APIServerConnection{
						1: mockConn,
					},
					apiConnlock: &sync.RWMutex{},
				}
				return session, mockConn
			},
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session, mockConn := tt.setupMock()
			err := session.ProxyTunnelMessageToApiserver(tt.message)

			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				if tt.message.MessageType == stream.MessageTypeData {
					assert.Equal(t, tt.message.Data, mockConn.writeBuf)
				}
				if tt.message.MessageType == stream.MessageTypeRemoveConnect {
					assert.True(t, mockConn.done)
				}
			}
		})
	}
}

func TestSession_AddAPIServerConnection(t *testing.T) {
	mockTun := &mockTunnel{}
	session := &Session{
		sessionID:     "test-session",
		tunnel:        mockTun,
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}

	streamServer := &StreamServer{
		nextMessageID: 0,
	}

	tests := []struct {
		name         string
		tunnelClosed bool
		expectError  bool
	}{
		{
			name:         "successful addition",
			tunnelClosed: false,
			expectError:  false,
		},
		{
			name:         "tunnel closed",
			tunnelClosed: true,
			expectError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session.tunnelClosed = tt.tunnelClosed
			mockConn := newMockAPIServerConnection()

			conn, err := session.AddAPIServerConnection(streamServer, mockConn)

			if tt.expectError {
				assert.Error(t, err)
				assert.Nil(t, conn)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, conn)
				assert.Equal(t, uint64(1), mockConn.GetMessageID())
				assert.Contains(t, session.apiServerConn, uint64(1))
			}
		})
	}
}

func TestSession_DeleteAPIServerConnection(t *testing.T) {
	mockConn := newMockAPIServerConnection()
	mockConn.SetMessageID(1)

	session := &Session{
		sessionID: "test-session",
		apiServerConn: map[uint64]APIServerConnection{
			1: mockConn,
		},
		apiConnlock: &sync.RWMutex{},
	}

	session.DeleteAPIServerConnection(mockConn)

	assert.NotContains(t, session.apiServerConn, uint64(1))
}

func TestSession_Serve(t *testing.T) {
	validMessage := stream.Message{
		MessageType: stream.MessageTypeData,
		ConnectID:   1,
		Data:        []byte("test data"),
	}
	validMessageBytes := validMessage.Bytes()

	tests := []struct {
		name            string
		setupMock       func() (*Session, *mockTunnel)
		setupMessages   func(*mockTunnel)
		expectedClosed  bool
		expectedTimeout bool
	}{
		{
			name: "successful message processing",
			setupMock: func() (*Session, *mockTunnel) {
				mockTun := newMockTunnel()
				mockConn := newMockAPIServerConnection()
				session := &Session{
					sessionID:     "test-session",
					tunnel:        mockTun,
					apiServerConn: map[uint64]APIServerConnection{1: mockConn},
					apiConnlock:   &sync.RWMutex{},
				}
				return session, mockTun
			},
			setupMessages: func(m *mockTunnel) {
				m.AddMessage(websocket.TextMessage, validMessageBytes, nil)
				m.AddMessage(0, nil, fmt.Errorf("exit test"))
			},
			expectedClosed:  true,
			expectedTimeout: false,
		},
		{
			name: "non-text message type",
			setupMock: func() (*Session, *mockTunnel) {
				mockTun := newMockTunnel()
				session := &Session{
					sessionID:     "test-session",
					tunnel:        mockTun,
					apiServerConn: make(map[uint64]APIServerConnection),
					apiConnlock:   &sync.RWMutex{},
				}
				return session, mockTun
			},
			setupMessages: func(m *mockTunnel) {
				m.AddMessage(websocket.BinaryMessage, []byte("binary data"), nil)
			},
			expectedClosed:  true,
			expectedTimeout: false,
		},
		{
			name: "invalid message format",
			setupMock: func() (*Session, *mockTunnel) {
				mockTun := newMockTunnel()
				session := &Session{
					sessionID:     "test-session",
					tunnel:        mockTun,
					apiServerConn: make(map[uint64]APIServerConnection),
					apiConnlock:   &sync.RWMutex{},
				}
				return session, mockTun
			},
			setupMessages: func(m *mockTunnel) {
				m.AddMessage(websocket.TextMessage, []byte("invalid message format"), nil)
			},
			expectedClosed:  true,
			expectedTimeout: false,
		},
		{
			name: "reader error",
			setupMock: func() (*Session, *mockTunnel) {
				mockTun := newMockTunnel()
				session := &Session{
					sessionID:     "test-session",
					tunnel:        mockTun,
					apiServerConn: make(map[uint64]APIServerConnection),
					apiConnlock:   &sync.RWMutex{},
				}
				return session, mockTun
			},
			setupMessages: func(m *mockTunnel) {
				m.AddMessage(0, nil, fmt.Errorf("reader error"))
			},
			expectedClosed:  true,
			expectedTimeout: false,
		},
		{
			name: "proxy error then success",
			setupMock: func() (*Session, *mockTunnel) {
				mockTun := newMockTunnel()
				session := &Session{
					sessionID:     "test-session",
					tunnel:        mockTun,
					apiServerConn: make(map[uint64]APIServerConnection),
					apiConnlock:   &sync.RWMutex{},
				}
				return session, mockTun
			},
			setupMessages: func(m *mockTunnel) {
				invalidMsg := stream.Message{
					MessageType: stream.MessageTypeData,
					ConnectID:   999, // Invalid connection ID
					Data:        []byte("test data"),
				}
				invalidMsgBytes := invalidMsg.Bytes()

				// First send message that will cause proxy error
				m.AddMessage(websocket.TextMessage, invalidMsgBytes, nil)
				// Then send valid message
				m.AddMessage(websocket.TextMessage, validMessageBytes, nil)
				// Finally exit
				m.AddMessage(0, nil, fmt.Errorf("exit test"))
			},
			expectedClosed:  true,
			expectedTimeout: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session, mockTun := tt.setupMock()
			tt.setupMessages(mockTun)

			done := make(chan struct{})
			go func() {
				session.Serve()
				close(done)
			}()

			select {
			case <-done:
				if tt.expectedTimeout {
					t.Error("Test completed before timeout when timeout was expected")
				}
			case <-time.After(100 * time.Millisecond):
				if !tt.expectedTimeout {
					t.Error("Test timed out when timeout was not expected")
				}
				session.Close()
				<-done
			}

			assert.Equal(t, tt.expectedClosed, session.tunnelClosed)
		})
	}
}

type blockingWriteConn struct {
	*mockAPIServerConnection
	writeStarted chan struct{}
	releaseWrite chan struct{}
	once         sync.Once
}

func (b *blockingWriteConn) WriteToAPIServer(data []byte) (int, error) {
	b.once.Do(func() { close(b.writeStarted) })
	<-b.releaseWrite
	return b.mockAPIServerConnection.WriteToAPIServer(data)
}

type blockingTunnel struct {
	writeStarted chan struct{}
	closedCh     chan struct{}
	closeOnce    sync.Once
	writeOnce    sync.Once
}

func (b *blockingTunnel) WriteMessage(_ *stream.Message) error {
	b.writeOnce.Do(func() { close(b.writeStarted) })
	<-b.closedCh
	return fmt.Errorf("tunnel closed")
}

func (b *blockingTunnel) WriteControl(_ int, _ []byte, _ time.Time) error { return nil }

func (b *blockingTunnel) Close() error {
	b.closeOnce.Do(func() { close(b.closedCh) })
	return nil
}

func (b *blockingTunnel) NextReader() (int, io.Reader, error) {
	return 0, nil, fmt.Errorf("closed")
}

func TestSession_ProxyTunnelMessageToApiserverDoesNotHoldLockAcrossWrite(t *testing.T) {
	blockedConn := &blockingWriteConn{
		mockAPIServerConnection: newMockAPIServerConnection(),
		writeStarted:            make(chan struct{}),
		releaseWrite:            make(chan struct{}),
	}
	blockedConn.SetMessageID(1)

	session := &Session{
		sessionID: "test-session",
		tunnel:    newMockTunnel(),
		apiServerConn: map[uint64]APIServerConnection{
			1: blockedConn,
		},
		apiConnlock: &sync.RWMutex{},
	}

	proxyDone := make(chan error, 1)
	go func() {
		proxyDone <- session.ProxyTunnelMessageToApiserver(&stream.Message{
			MessageType: stream.MessageTypeData,
			ConnectID:   1,
			Data:        []byte("payload"),
		})
	}()

	select {
	case <-blockedConn.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WriteToAPIServer to start")
	}

	// While connection 1 is blocked writing to apiserver, another stream must be able
	// to register and deregister on the same session without blocking on apiConnlock.
	otherDone := make(chan struct{})
	go func() {
		defer close(otherDone)
		added, err := session.AddAPIServerConnection(&StreamServer{}, newMockAPIServerConnection())
		if err == nil {
			session.DeleteAPIServerConnection(added)
		}
	}()

	select {
	case <-otherDone:
	case <-time.After(2 * time.Second):
		close(blockedConn.releaseWrite)
		t.Fatal("AddAPIServerConnection/DeleteAPIServerConnection deadlocked while ProxyTunnelMessageToApiserver was writing")
	}

	close(blockedConn.releaseWrite)
	select {
	case err := <-proxyDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("proxy did not return after the blocked write was released")
	}
}

func TestSession_CloseUnblocksTunnelBeforeNotifyingConnections(t *testing.T) {
	tun := &blockingTunnel{
		writeStarted: make(chan struct{}),
		closedCh:     make(chan struct{}),
	}
	session := &Session{
		sessionID:     "test-session",
		tunnel:        tun,
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}

	req := &http.Request{
		URL:    &url.URL{Path: "/api/v1/namespaces/default/pods/p/log"},
		Header: make(http.Header),
	}
	logConn, err := session.AddAPIServerConnection(&StreamServer{}, &ContainerLogsConnection{
		r:            &restful.Request{Request: req.WithContext(context.Background())},
		flush:        &MockWriter{},
		session:      session,
		ctx:          context.Background(),
		edgePeerStop: make(chan struct{}),
		closeChan:    make(chan bool),
	})
	require.NoError(t, err)

	serveDone := make(chan error, 1)
	go func() {
		defer session.DeleteAPIServerConnection(logConn)
		serveDone <- logConn.Serve()
	}()

	select {
	case <-tun.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SendConnection WriteToTunnel")
	}

	closeDone := make(chan struct{})
	go func() {
		session.Close()
		session.Close() // Verify Close is idempotent.
		close(closeDone)
	}()

	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Session.Close deadlocked while connection was blocked in WriteToTunnel")
	}

	select {
	case err := <-serveDone:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("logConnection.Serve did not exit after Session.Close")
	}

	assert.True(t, session.tunnelClosed)
}

type blockingPartialWriter struct {
	writeStarted chan struct{}
	releaseWrite chan struct{}
	once         sync.Once
	mu           sync.Mutex
	written      [][]byte
}

func (w *blockingPartialWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.writeStarted) })
	<-w.releaseWrite
	w.mu.Lock()
	cp := append([]byte(nil), p...)
	w.written = append(w.written, cp)
	w.mu.Unlock()
	return len(p), nil
}

func (w *blockingPartialWriter) writesCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.written)
}

func TestSession_DeleteAPIServerConnectionWaitsForWriteAndRejectsLateWrites(t *testing.T) {
	writer := &blockingPartialWriter{
		writeStarted: make(chan struct{}),
		releaseWrite: make(chan struct{}),
	}
	session := &Session{
		sessionID:     "test-session",
		tunnel:        newMockTunnel(),
		apiServerConn: make(map[uint64]APIServerConnection),
		apiConnlock:   &sync.RWMutex{},
	}

	metricsConn, err := session.AddAPIServerConnection(&StreamServer{}, &ContainerMetricsConnection{
		writer:       writer,
		session:      session,
		ctx:          context.Background(),
		edgePeerStop: make(chan struct{}, 2),
		closeChan:    make(chan bool),
	})
	require.NoError(t, err)

	proxyDone := make(chan error, 1)
	go func() {
		proxyDone <- session.ProxyTunnelMessageToApiserver(&stream.Message{
			MessageType: stream.MessageTypeData,
			ConnectID:   metricsConn.GetMessageID(),
			Data:        []byte("metric-line\n"),
		})
	}()

	select {
	case <-writer.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WriteToAPIServer to start")
	}

	deleteDone := make(chan struct{})
	go func() {
		session.DeleteAPIServerConnection(metricsConn)
		close(deleteDone)
	}()

	// Teardown of this connection must wait for its active write to finish.
	select {
	case <-deleteDone:
		close(writer.releaseWrite)
		t.Fatal("DeleteAPIServerConnection returned while WriteToAPIServer was still running")
	case <-time.After(100 * time.Millisecond):
	}

	// Other connections on the same session must still be able to add and delete cleanly.
	otherDone := make(chan struct{})
	go func() {
		defer close(otherDone)
		other, addErr := session.AddAPIServerConnection(&StreamServer{}, newMockAPIServerConnection())
		if addErr == nil {
			session.DeleteAPIServerConnection(other)
		}
	}()
	select {
	case <-otherDone:
	case <-time.After(2 * time.Second):
		close(writer.releaseWrite)
		t.Fatal("other connection operations blocked while DeleteAPIServerConnection waited on conn 1 write")
	}

	close(writer.releaseWrite)
	select {
	case err := <-proxyDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("proxy did not return after the blocked write was released")
	}

	select {
	case <-deleteDone:
	case <-time.After(2 * time.Second):
		t.Fatal("DeleteAPIServerConnection did not return after WriteToAPIServer finished")
	}

	// Post-lookup/late writes after teardown must fail without calling the underlying writer.
	_, err = metricsConn.WriteToAPIServer([]byte("late"))
	require.ErrorIs(t, err, errConnectionClosed)
	assert.Equal(t, 1, writer.writesCount())
}
