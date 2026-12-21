package application

import (
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"

	"github.com/kubeedge/beehive/pkg/core/model"

	genericinformers "github.com/kubeedge/kubeedge/cloud/pkg/common/informers"
	"github.com/kubeedge/kubeedge/cloud/pkg/common/messagelayer"
)

// holdingLayer records every message sent to the edge and holds the first
// message for holdNode until release is closed.
type holdingLayer struct {
	messagelayer.MessageLayer

	holdNode string
	held     chan struct{}
	release  chan struct{}
	sends    chan string

	mu      sync.Mutex
	sent    []string
	holding bool
}

func (l *holdingLayer) Send(msg model.Message) error {
	key := msg.GetResource() + "@" + msg.GetResourceVersion()
	l.mu.Lock()
	l.sent = append(l.sent, key)
	hold := !l.holding && strings.HasPrefix(msg.GetResource(), "node/"+l.holdNode+"/")
	if hold {
		l.holding = true
	}
	l.mu.Unlock()
	l.sends <- key
	if hold {
		close(l.held)
		<-l.release
	}
	return nil
}

func TestAddListenerGetsUpdatesSentDuringInitialList(t *testing.T) {
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	pod := func(name, rv string) *corev1.Pod {
		return &corev1.Pod{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", ResourceVersion: rv},
		}
	}

	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	if err := indexer.Add(pod("p1", "1")); err != nil {
		t.Fatal(err)
	}
	layer := &holdingLayer{
		holdNode: "edge-new",
		held:     make(chan struct{}),
		release:  make(chan struct{}),
		sends:    make(chan string, 100),
	}
	h := &CommonResourceEventHandler{
		events:          make(chan watch.Event, 100),
		listenerManager: newListenerManager(),
		messageLayer:    layer,
		gvr:             gvr,
		informer:        &genericinformers.InformerPair{Lister: cache.NewGenericLister(indexer, gvr.GroupResource())},
	}
	go h.dispatchEvents()
	defer close(h.events)

	h.listenerManager.AddListener(NewSelectorListener("old", "edge-old", gvr, NewSelector("", "")))

	added := make(chan error, 1)
	go func() {
		added <- h.AddListener(NewSelectorListener("new", "edge-new", gvr, NewSelector("", "")))
	}()
	<-layer.held // AddListener is sending its snapshot (p1 at version 1)

	// p1 changes while the snapshot is still being sent.
	if err := indexer.Update(pod("p1", "2")); err != nil {
		t.Fatal(err)
	}
	h.events <- watch.Event{Type: watch.Modified, Object: pod("p1", "2")}
	// dispatchEvents handles events in order, so once the barrier reaches
	// edge-old, it has finished sending p1 version 2 to every listener.
	h.events <- watch.Event{Type: watch.Modified, Object: pod("barrier", "3")}
	waitForSend(t, layer, "node/edge-old/default/pod/barrier@3")

	close(layer.release)
	if err := <-added; err != nil {
		t.Fatalf("AddListener: %v", err)
	}

	layer.mu.Lock()
	defer layer.mu.Unlock()
	for _, s := range layer.sent {
		if s == "node/edge-new/default/pod/p1@2" {
			return
		}
	}
	t.Errorf("edge-new never got p1 version 2; messages sent: %v", layer.sent)
}

func waitForSend(t *testing.T, l *holdingLayer, key string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case s := <-l.sends:
			if s == key {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", key)
		}
	}
}
