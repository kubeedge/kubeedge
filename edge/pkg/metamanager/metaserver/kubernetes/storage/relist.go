package storage

import (
	"context"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator/watchhook"
	"github.com/kubeedge/kubeedge/pkg/metaserver"
)

const (
	// servedTTL is how long after a list its watch may come. client-go reopens a watch after 5
	// minutes at the earliest.
	servedTTL = 5 * time.Minute
	// preparedTTL is how long a client has to list again after it was told to.
	preparedTTL = time.Minute
)

// relists tells the watch that follows a list from a reopened one, which may have missed events:
// both carry a resourceVersion. A client that reopens a watch is told to list again, once its
// list has come from the cloud. Without that the watch goes on as it is, because the client
// would replace its objects with the local list, which may hold less.
type relists struct {
	lock sync.Mutex
	// served holds the lists whose watch has not come yet, and the pages whose next has not.
	served map[listRequest][]servedList
	// prepared holds the lists of the clients told to list again.
	prepared map[listRequest]*preparedList
}

// listRequest is what a list and its watch have in common. In served, resourceVersion is the
// list's own, or the continue token of a page; in prepared it is empty.
type listRequest struct {
	key, labels, fields, resourceVersion string
}

type servedList struct {
	deletes uint64 // deletesSeen before the list
	expires time.Time
}

type preparedList struct {
	list    *unstructured.UnstructuredList
	deletes uint64 // deletesSeen before the list
	// resourceVersion is the one of the watch that was refused, from which client-go lists.
	resourceVersion string
	taken           bool
}

func newRelists() *relists {
	return &relists{served: map[listRequest][]servedList{}, prepared: map[listRequest]*preparedList{}}
}

// listRequestOf leaves key empty if ctx names no resource, and such requests are not tracked.
func listRequestOf(ctx context.Context, options *metainternalversion.ListOptions, resourceVersion string) listRequest {
	key, err := metaserver.KeyFuncReq(ctx, "")
	if err != nil {
		return listRequest{}
	}
	r := listRequest{key: key, resourceVersion: resourceVersion}
	if options.LabelSelector != nil {
		r.labels = options.LabelSelector.String()
	}
	if options.FieldSelector != nil {
		r.fields = options.FieldSelector.String()
	}
	return r
}

// deletesSeen counts the DELETEDs that reached the edge for the resource of r.
func (r listRequest) deletesSeen() uint64 {
	gvr, namespace, _ := metaserver.ParseKey(r.key)
	return watchhook.DeletesSeen(gvr, namespace)
}

// addServed allows one watch from r, or keeps deletes for the next page.
func (l *relists) addServed(r listRequest, deletes uint64) {
	l.lock.Lock()
	defer l.lock.Unlock()
	now := time.Now()
	for k, lists := range l.served {
		// The lists of a key expire in order.
		for len(lists) > 0 && now.After(lists[0].expires) {
			lists = lists[1:]
		}
		if len(lists) == 0 {
			delete(l.served, k)
		} else {
			l.served[k] = lists
		}
	}
	l.served[r] = append(l.served[r], servedList{deletes, now.Add(servedTTL)})
}

// takeServed uses up what addServed added. It returns deletesSeen before the list.
func (l *relists) takeServed(r listRequest) (deletes uint64, ok bool) {
	l.lock.Lock()
	defer l.lock.Unlock()
	now := time.Now()
	for lists := l.served[r]; len(lists) > 0; {
		first := lists[0]
		if lists = lists[1:]; len(lists) == 0 {
			delete(l.served, r)
		} else {
			l.served[r] = lists
		}
		if !now.After(first.expires) {
			return first.deletes, true
		}
	}
	return 0, false
}

func (l *relists) addPrepared(r listRequest, p *preparedList) {
	p.resourceVersion, r.resourceVersion = r.resourceVersion, ""
	l.lock.Lock()
	defer l.lock.Unlock()
	l.prepared[r] = p
	time.AfterFunc(preparedTTL, func() {
		l.lock.Lock()
		defer l.lock.Unlock()
		if l.prepared[r] == p {
			delete(l.prepared, r)
		}
	})
}

// takePrepared returns the list prepared for r, once, so that a later list is not an old one.
// With anyVersion, because the cloud does not answer, it returns the one for the same objects,
// whoever it was prepared for. It returns none if an object was deleted since: the client would
// keep that object for as long as the cloud does not answer.
func (l *relists) takePrepared(r listRequest, anyVersion bool) *preparedList {
	resourceVersion := r.resourceVersion
	r.resourceVersion = ""
	l.lock.Lock()
	defer l.lock.Unlock()
	p := l.prepared[r]
	if p == nil || p.deletes != r.deletesSeen() || !anyVersion && (p.taken || p.resourceVersion != resourceVersion) {
		return nil
	}
	if !anyVersion {
		p.taken = true
	}
	return &preparedList{list: p.list.DeepCopy(), deletes: p.deletes}
}

// prepareRelist gets the list the client needs from the cloud, and reports whether it did.
func (r *REST) prepareRelist(ctx context.Context, options *metainternalversion.ListOptions) bool {
	request := listRequestOf(ctx, options, options.ResourceVersion)
	deletes := request.deletesSeen()
	list, err := r.listFromCloud(ctx, &metainternalversion.ListOptions{
		LabelSelector:   options.LabelSelector,
		FieldSelector:   options.FieldSelector,
		ResourceVersion: options.ResourceVersion,
	})
	if err != nil {
		return false
	}
	r.relists.addPrepared(request, &preparedList{list: list, deletes: deletes})
	return true
}

// expiredWatch tells the client to list again. It is an event, as from the apiserver, because
// client-go's RetryWatcher retries for good when the request itself fails.
func expiredWatch(resourceVersion string) watch.Interface {
	status := errors.NewResourceExpired("events may have been missed since resourceVersion " + resourceVersion).Status()
	// The serializer does not set it, and client-go cannot decode the event without it.
	status.SetGroupVersionKind(metav1.Unversioned.WithKind("Status"))
	ch := make(chan watch.Event, 1)
	ch <- watch.Event{Type: watch.Error, Object: &status}
	close(ch)
	return watch.NewProxyWatcher(ch)
}
