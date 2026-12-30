package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/tools/cache"

	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/agent"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator"
	fakeclient "github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator/fake"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator/watchhook"
	"github.com/kubeedge/kubeedge/pkg/metaserver"
)

// relistTest is a REST whose cloud answers lists with resourceVersion listRV and approves watches.
type relistTest struct {
	*REST
	t         *testing.T
	ctx       context.Context
	connected bool
	listFails bool
	listRV    string
	next      string // the continue token of the list
	items     atomic.Value
	rows      []models.MetaV2
	lists     atomic.Int32
}

// newRelistTest uses its own resource, because the deletes watchhook remembers outlive a test.
func newRelistTest(t *testing.T, resource string) *relistTest {
	r := &relistTest{t: t, connected: true, listRV: "100"}
	r.items.Store("[]")
	fake := fakeclient.Client{
		GetRevisionF: func() uint64 { return 50 },
		ListF: func(context.Context, string) (imitator.Resp, error) {
			return imitator.Resp{Kvs: &r.rows, Revision: 50}, nil
		},
		WatchF: func(ctx context.Context, _ string, _ uint64) <-chan watch.Event {
			ch := make(chan watch.Event)
			go func() {
				<-ctx.Done()
				close(ch)
			}()
			return ch
		},
	}
	patches := gomonkey.NewPatches()
	t.Cleanup(patches.Reset)
	patches.ApplyFunc(connect.IsConnected, func() bool { return r.connected }).
		ApplyFunc(beehiveContext.SendSync, func(_ string, msg model.Message, _ time.Duration) (model.Message, error) {
			app, err := metaserver.MsgToApplication(msg)
			if err != nil {
				return model.Message{}, err
			}
			if app.Verb == metaserver.List {
				r.lists.Add(1)
			}
			if app.Verb == metaserver.List && r.listFails {
				return model.Message{}, fmt.Errorf("timeout")
			}
			content, _ := json.Marshal(metaserver.Application{
				Status: metaserver.Approved,
				RespBody: []byte(fmt.Sprintf(`{"apiVersion":"v1","kind":"List","metadata":{"resourceVersion":%q,"continue":%q},"items":%s}`,
					r.listRV, r.next, r.items.Load())),
			})
			return model.Message{Content: content}, nil
		}).
		// The real one syncs in the background, which would go on in the next test.
		ApplyMethodFunc(agent.DefaultAgent, "CloseApplication", func(id string) { agent.DefaultAgent.Applications.Delete(id) }).
		ApplyGlobalVar(&imitator.DefaultV2Client, fake)

	rest, err := NewREST()
	if err != nil {
		t.Fatal(err)
	}
	r.REST = rest
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.ctx = request.WithRequestInfo(ctx, &request.RequestInfo{
		IsResourceRequest: true,
		APIPrefix:         "apis",
		APIGroup:          "test.io",
		APIVersion:        "v1",
		Resource:          resource,
		Namespace:         "default",
	})
	return r
}

func (r *relistTest) list() string {
	r.t.Helper()
	list, err := r.List(r.ctx, &metainternalversion.ListOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	return list.(*unstructured.UnstructuredList).GetResourceVersion()
}

// expired opens a watch from rv and reports whether the client was told to list again.
func (r *relistTest) expired(rv string) bool {
	r.t.Helper()
	w, err := r.Watch(r.ctx, &metainternalversion.ListOptions{ResourceVersion: rv})
	if err != nil {
		r.t.Fatalf("watch from %q: %v", rv, err)
	}
	defer w.Stop()
	select {
	case e := <-w.ResultChan():
		if e.Type == watch.Added { // a replayed row
			return false
		}
		if e.Type != watch.Error || !apierrors.IsResourceExpired(apierrors.FromObject(e.Object)) {
			r.t.Fatalf("watch from %q: event %v", rv, e)
		}
		return true
	case <-time.After(50 * time.Millisecond):
		return false
	}
}

func TestWatchReopenedMustRelist(t *testing.T) {
	r := newRelistTest(t, "reopened")
	if !r.expired("90") {
		t.Error("a watch that follows no list was accepted")
	}
	rv := r.list()
	if r.expired(rv) {
		t.Fatal("the watch after a list was refused, the client would list forever")
	}
	if !r.expired(rv) {
		t.Error("the watch was reopened from the list's resourceVersion without a new list")
	}
	for _, start := range []string{"", "0"} {
		if r.expired(start) {
			t.Errorf("a watch from %q was refused", start)
		}
	}
}

// Without the cloud's list, the client would replace its objects with the local ones.
func TestWatchReopenedWithoutCloud(t *testing.T) {
	r := newRelistTest(t, "withoutcloud")
	r.connected = false
	if r.expired("90") {
		t.Error("told to list again offline")
	}
	r.connected, r.listFails = true, true
	if r.expired("90") {
		t.Error("told to list again while the cloud does not answer lists")
	}
}

// The cloud can stop answering after the client was told to list again.
func TestRelistIsPrepared(t *testing.T) {
	r := newRelistTest(t, "prepareds")
	// Without rows, the local list has no resourceVersion.
	r.rows = []models.MetaV2{{Value: `{"apiVersion":"test.io/v1","kind":"Row","metadata":{"name":"row","namespace":"default","resourceVersion":"40"}}`}}
	if !r.expired("90") {
		t.Fatal("a reopened watch was accepted")
	}
	list := func(rv string, limit int64, want, problem string) {
		t.Helper()
		l, err := r.List(r.ctx, &metainternalversion.ListOptions{ResourceVersion: rv, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		if got := l.(*unstructured.UnstructuredList).GetResourceVersion(); got != want {
			t.Errorf("%s: got the list at %s, want %s", problem, got, want)
		}
	}
	r.listRV = "110"
	list("95", 0, "110", "the prepared list went to a client it was not prepared for")
	list("90", 0, "100", "the prepared list was not served")
	list("90", 0, "110", "the prepared list was served twice")
	if r.expired("100") {
		t.Error("the watch after the prepared list was refused")
	}

	r.listFails = true
	for _, rv := range []string{"", "0", "90", "95"} {
		list(rv, 0, "100", "without the cloud, the local list was served")
	}
	list("90", 10, "100", "without the cloud, the local list was served to a client that pages")

	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("test.io/v1")
	obj.SetKind("Prepared")
	obj.SetNamespace("default")
	obj.SetName("a")
	watchhook.Trigger(watch.Event{Type: watch.Deleted, Object: obj})
	list("90", 0, "50", "the prepared list may hold an object deleted since")

	r.listFails = false
	if !r.expired("90") {
		t.Fatal("a reopened watch was accepted")
	}
	r.listRV = "120"
	watchhook.Trigger(watch.Event{Type: watch.Deleted, Object: obj})
	list("90", 0, "120", "its own client got a prepared list that may hold an object deleted since")
}

func TestWatchDeleteBetweenListAndWatch(t *testing.T) {
	r := newRelistTest(t, "deletes")
	// Without rows, the local list has no resourceVersion.
	r.rows = []models.MetaV2{{Value: `{"apiVersion":"test.io/v1","kind":"Row","metadata":{"name":"row","namespace":"default","resourceVersion":"40"}}`}}
	deleted := func(namespace string) {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion("test.io/v1")
		obj.SetKind("Delete")
		obj.SetNamespace(namespace)
		obj.SetName("a")
		// The stored object's, below the list's, as in a DELETE sent without one.
		obj.SetResourceVersion("41")
		watchhook.Trigger(watch.Event{Type: watch.Deleted, Object: obj})
	}
	deleted("default")
	rv := r.list()
	deleted("other")
	if r.expired(rv) {
		t.Error("refused for a delete before the list, or in another namespace")
	}
	rv = r.list()
	deleted("default")
	if !r.expired(rv) {
		t.Error("the client was not told about an object deleted after a cloud list")
	}
	if r.expired(r.list()) {
		t.Error("refused after a new list")
	}

	r.listFails = true
	rv = r.list()
	deleted("default")
	r.listFails = false
	if !r.expired(rv) {
		t.Error("the client was not told about an object deleted after a local list")
	}
}

// A list allows only the first watch after it, also when that one is served offline.
func TestWatchOfflineUsesUpTheList(t *testing.T) {
	r := newRelistTest(t, "usedup")
	rv := r.list()
	r.connected = false
	if r.expired(rv) {
		t.Fatal("the watch after a list was refused")
	}
	r.connected = true
	if !r.expired(rv) {
		t.Error("the reopened watch was accepted")
	}
}

func TestWatchAfterPagedList(t *testing.T) {
	r := newRelistTest(t, "pageds")
	r.next = "page-2"
	r.list()
	r.next = ""
	rv := r.list()
	if r.expired(rv) {
		t.Error("the watch after the last page was refused")
	}
	if !r.expired(rv) {
		t.Error("a page that is not the last one allowed a watch")
	}

	r.next = "page-2"
	r.list()
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("test.io/v1")
	obj.SetKind("Paged")
	obj.SetNamespace("default")
	obj.SetName("a")
	watchhook.Trigger(watch.Event{Type: watch.Deleted, Object: obj})
	r.next = ""
	list, err := r.List(r.ctx, &metainternalversion.ListOptions{Continue: "page-2"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.expired(list.(*unstructured.UnstructuredList).GetResourceVersion()) {
		t.Error("the client was not told about an object deleted between two pages")
	}
}

func TestServedListsExpire(t *testing.T) {
	l := newRelists()
	request := listRequest{key: "/test.io/v1/expired/default/null", resourceVersion: "1"}
	past := time.Now().Add(-time.Second)
	l.served[request] = []servedList{{1, past}, {2, time.Now().Add(time.Minute)}}
	if deletes, ok := l.takeServed(request); !ok || deletes != 2 {
		t.Errorf("took %d, %v, want the list that has not expired", deletes, ok)
	}
	l.served[request] = []servedList{{1, past}}
	if _, ok := l.takeServed(request); ok {
		t.Error("took an expired list")
	}
	l.served[request] = []servedList{{1, past}}
	l.addServed(listRequest{key: "/test.io/v1/other/default/null"}, 0)
	if len(l.served) != 1 {
		t.Errorf("expired lists were kept: %v", l.served)
	}
}

// A client-go reflector drops an object deleted while its watch was closed, and does not list
// again and again.
func TestReflectorDropsObjectDeletedWhileWatchClosed(t *testing.T) {
	const kept = `{"apiVersion":"test.io/v1","kind":"Reflected","metadata":{"name":"kept","namespace":"default","resourceVersion":"40"}}`
	const ghost = `{"apiVersion":"test.io/v1","kind":"Reflected","metadata":{"name":"ghost","namespace":"default","resourceVersion":"41"}}`
	r := newRelistTest(t, "reflecteds")
	r.items.Store("[" + kept + "," + ghost + "]")
	r.rows = []models.MetaV2{{Value: kept}}

	watches := make(chan watch.Interface, 10)
	store := cache.NewStore(cache.MetaNamespaceKeyFunc)
	reflector := cache.NewReflector(&cache.ListWatch{
		ListFunc: func(o metav1.ListOptions) (runtime.Object, error) {
			return r.List(r.ctx, &metainternalversion.ListOptions{ResourceVersion: o.ResourceVersion})
		},
		WatchFunc: func(o metav1.ListOptions) (watch.Interface, error) {
			w, err := r.Watch(r.ctx, &metainternalversion.ListOptions{ResourceVersion: o.ResourceVersion})
			if err == nil {
				watches <- w
			}
			return w, err
		},
	}, &unstructured.Unstructured{}, store, 0)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		reflector.Run(stop)
	}()
	defer func() {
		close(stop)
		<-stopped
	}()

	open := func() watch.Interface {
		select {
		case w := <-watches:
			return w
		case <-time.After(10 * time.Second):
			t.Fatal("no watch opened")
			return nil
		}
	}
	first := open()
	// The replayed row moves the reflector to its resourceVersion.
	if err := wait.PollUntilContextTimeout(r.ctx, 10*time.Millisecond, 5*time.Second, true, func(context.Context) (bool, error) {
		return len(store.ListKeys()) == 2 && reflector.LastSyncResourceVersion() == "40", nil
	}); err != nil {
		t.Fatalf("the reflector holds %v at %s", store.ListKeys(), reflector.LastSyncResourceVersion())
	}

	r.items.Store("[" + kept + "]")
	first.Stop()
	open()
	if err := wait.PollUntilContextTimeout(r.ctx, 10*time.Millisecond, 5*time.Second, true, func(context.Context) (bool, error) {
		return len(store.ListKeys()) == 1, nil
	}); err != nil {
		t.Errorf("the deleted object stayed: %v", store.ListKeys())
	}
	time.Sleep(3 * time.Second) // longer than the reflector's first backoffs
	if n := r.lists.Load(); n != 2 {
		t.Errorf("%d lists, want 2", n)
	}
}
