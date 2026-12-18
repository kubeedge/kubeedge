package cloudstream

import (
	"errors"
	"fmt"
	"sync"

	"github.com/kubeedge/kubeedge/pkg/stream"
)

var errConnectionClosed = errors.New("apiserver connection closed")

// connectionWriteLock serializes writes to a connection's apiserver peer and
// lets teardown wait for any active write while blocking subsequent ones.
type connectionWriteLock struct {
	mu     sync.Mutex
	closed bool
}

func (w *connectionWriteLock) write(fn func() (int, error)) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errConnectionClosed
	}
	return fn()
}

func (w *connectionWriteLock) closeWrite() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

const (
	httpScheme        = "http"
	defaultServerHost = "127.0.0.1"
)

// APIServerConnection indicates a connection request originally made by kube-apiserver to kubelet
// There are basically three types of connection requests : containersLogs, containerExec, Metric
// Cloudstream module first intercepts the connection request and then sends the request data through the tunnel (websocket) to edgestream module
type APIServerConnection interface {
	fmt.Stringer
	// SendConnection indicates send EdgedConnection to edge
	SendConnection() (stream.EdgedConnection, error)
	// WriteToTunnel indicates writing message to tunnel
	WriteToTunnel(m *stream.Message) error
	// WriteToAPIServer indicates writing data to apiserver response
	WriteToAPIServer(p []byte) (n int, err error)
	// SetMessageID indicates set messageid for it`s connection
	// Every APIServerConnection has his unique message id
	SetMessageID(id uint64)
	GetMessageID() uint64
	// Serve indicates handling his own logic
	Serve() error
	// SetEdgePeerDone indicates send specifical message to let edge peer exist
	SetEdgePeerDone()
	// EdgePeerDone indicates whether edge peer ends
	EdgePeerDone() chan struct{}
}
