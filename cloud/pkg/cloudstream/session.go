/*
Copyright 2020 The KubeEdge Authors.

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
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/gorilla/websocket"
	"k8s.io/klog/v2"

	"github.com/kubeedge/kubeedge/pkg/stream"
)

// errConnectionNotFound means that the handler of the connection has returned: its client has gone.
var errConnectionNotFound = errors.New("can not find apiServer connection")

// Session indicates one tunnel connection (default websocket) from edgecore
// And multiple kube-apiserver initiated requests to this edgecore
type Session struct {
	// sessionID indicates the unique id of session
	sessionID string

	// tunnel indicates  a tunnel connection between edgecore and cloudcore
	// default is websocket
	tunnel stream.SafeWriteTunneler
	// tunnelClosed indicates whether tunnel closed
	tunnelClosed bool

	// apiServerConn indicates a connection request made by multiple apiserver to one edgecore
	apiServerConn map[uint64]APIServerConnection
	apiConnlock   *sync.RWMutex

	// droppedMessages counts the data messages of each connection that did not reach its client, and
	// endedConnections holds the ids that the edge ended last. Only Serve uses them.
	droppedMessages  map[uint64]int
	endedConnections endedConnections
}

// endedConnectionsKept bounds the ids remembered after the edge ends them. Their late data comes within
// milliseconds, so this only needs to cover the connections that end in that time.
const endedConnectionsKept = 256

// endedConnections is a fixed-size set of the connection ids that the edge ended last.
type endedConnections struct {
	ids  map[uint64]struct{}
	ring [endedConnectionsKept]uint64
	next int
}

func (e *endedConnections) add(id uint64) {
	if e.ids == nil {
		e.ids = make(map[uint64]struct{}, endedConnectionsKept)
	}
	if _, ok := e.ids[id]; ok {
		return
	}
	if len(e.ids) == endedConnectionsKept {
		delete(e.ids, e.ring[e.next])
	}
	e.ring[e.next] = id
	e.next = (e.next + 1) % endedConnectionsKept
	e.ids[id] = struct{}{}
}

func (e *endedConnections) has(id uint64) bool {
	_, ok := e.ids[id]
	return ok
}

func (s *Session) WriteMessageToTunnel(m *stream.Message) error {
	return s.tunnel.WriteMessage(m)
}

func (s *Session) Close() {
	s.apiConnlock.Lock()
	defer s.apiConnlock.Unlock()
	for _, c := range s.apiServerConn {
		c.SetEdgePeerDone()
	}
	s.tunnel.Close()
	s.tunnelClosed = true
}

// Serve read tunnel message ,and write to specific apiserver connection
func (s *Session) Serve() {
	defer s.Close()

	for {
		t, r, err := s.tunnel.NextReader()
		if err != nil {
			klog.Errorf("get %v reader error %v", s.String(), err)
			return
		}
		if t != websocket.TextMessage {
			klog.Errorf("Websocket message type must be %v type", websocket.TextMessage)
			return
		}
		message, err := stream.ReadMessageFromTunnel(r)
		if err != nil {
			klog.Errorf("Read message from tunnel %v error %v", s.String(), err)
			return
		}

		s.logDroppedMessage(message, s.ProxyTunnelMessageToApiserver(message))
	}
}

// logDroppedMessage logs the first data message that a connection drops, and the total once the edge ends it.
// After a client disconnects, the edge sends data until it learns of it, often more than a thousand messages,
// and some may still come after it ended the connection.
func (s *Session) logDroppedMessage(message *stream.Message, err error) {
	id := message.ConnectID
	switch message.MessageType {
	case stream.MessageTypeData:
		if err == nil {
			return
		}
		if s.endedConnections.has(id) {
			klog.V(4).Infof("%s: dropped data of apiServer connection id %v after the edge ended it", s.String(), id)
			return
		}
		if s.droppedMessages == nil {
			s.droppedMessages = make(map[uint64]int)
		}
		s.droppedMessages[id]++
		if s.droppedMessages[id] > 1 {
			return
		}
		if errors.Is(err, errConnectionNotFound) {
			klog.Infof("%s: dropping the data of apiServer connection id %v, its client has gone", s.String(), id)
		} else {
			klog.Warningf("%s: dropping the data of apiServer connection id %v, the write to its client failed: %v", s.String(), id, err)
		}
	case stream.MessageTypeRemoveConnect:
		s.endedConnections.add(id)
		if n := s.droppedMessages[id]; n > 0 {
			klog.Infof("%s: the edge ended apiServer connection id %v, dropped %d data messages", s.String(), id, n)
			delete(s.droppedMessages, id)
		}
	default:
	}
}

func (s *Session) ProxyTunnelMessageToApiserver(message *stream.Message) error {
	s.apiConnlock.RLock()
	defer s.apiConnlock.RUnlock()
	kubeCon, ok := s.apiServerConn[message.ConnectID]
	if !ok {
		return fmt.Errorf("%w id %v in %v", errConnectionNotFound,
			message.ConnectID, s.String())
	}
	switch message.MessageType {
	case stream.MessageTypeRemoveConnect:
		klog.V(6).Infof("delete connection %v from %v", message.ConnectID, s.String())
		kubeCon.SetEdgePeerDone()
	case stream.MessageTypeData:
		for i := 0; i < len(message.Data); {
			n, err := kubeCon.WriteToAPIServer(message.Data[i:])
			if err != nil {
				return err
			}
			i += n
		}
	default:
	}
	return nil
}

func (s *Session) String() string {
	return fmt.Sprintf("Tunnel session [%v]", s.sessionID)
}

func (s *Session) AddAPIServerConnection(ss *StreamServer, connection APIServerConnection) (APIServerConnection, error) {
	id := atomic.AddUint64(&(ss.nextMessageID), 1)

	s.apiConnlock.Lock()
	defer s.apiConnlock.Unlock()

	if s.tunnelClosed {
		return nil, fmt.Errorf("the tunnel connection of %v has closed", s.String())
	}
	connection.SetMessageID(id)
	s.apiServerConn[id] = connection
	klog.Infof("Add a new apiserver connection %s in to %s", connection.String(), s.String())
	return connection, nil
}

func (s *Session) DeleteAPIServerConnection(con APIServerConnection) {
	s.apiConnlock.Lock()
	delete(s.apiServerConn, con.GetMessageID())
	// Other operations do not affect the release of the lock,
	// but will increase the lock holding time,
	// so the lock needs to be released in advance.
	s.apiConnlock.Unlock()
	klog.Infof("Delete a apiserver connection %s from %s", con.String(), s.String())
}
