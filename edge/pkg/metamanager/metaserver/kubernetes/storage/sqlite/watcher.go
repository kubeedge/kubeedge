/*
Copyright 2016 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-----------------------------------------------------------------------------
CHANGELOG
KubeEdge Authors:
- This File is drive from kubernetes/staging/src/k8s.io/apiserver/pkg/storage/etcd3/store.go
- Refactor to adapter imitator
*/

package sqlite

import (
	"context"
	"fmt"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/apiserver/pkg/storage"
	"k8s.io/klog/v2"

	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/agent"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/metaserver/kubernetes/storage/sqlite/imitator"
	"github.com/kubeedge/kubeedge/pkg/metaserver"
	"github.com/kubeedge/kubeedge/pkg/metaserver/util"
)

const (
	// We have set a buffer in order to reduce times of context switches.
	incomingBufSize = 100
	outgoingBufSize = 100
	// maxQueued is how many events may come while a client reads the existing objects.
	maxQueued = 1000
)

type watcher struct {
	client imitator.Client
	codec  runtime.Codec
}

// watchChan implements watch.Interface.
type watchChan struct {
	watcher           *watcher
	key               string
	initialRev        int64
	recursive         bool
	internalPred      storage.SelectionPredicate
	ctx               context.Context
	cancel            context.CancelFunc
	incomingEventChan chan *watch.Event
	// added is map show an obj whether it has been added to watch chan before
	added      map[string]bool
	resultChan chan watch.Event
	errChan    chan error
	// replayed holds the objects sync read, by key, until the queued events are sent.
	replayed map[string]runtime.Object
}

func newWatcher(client imitator.Client, codec runtime.Codec) *watcher {
	return &watcher{
		client: client,
		codec:  codec,
	}
}

// To implement Receiver
func (wc *watchChan) Receive(e watch.Event) error {
	wc.sendEvent(&e)
	return nil
}

// Watch watches on a key and returns a watch.Interface that transfers relevant notifications.
// If rev is zero, it will return the existing object(s) and then start watching from
// the maximum revision+1 from returned objects.
// If rev is non-zero, it will watch events happened after given revision.
// If recursive is false, it watches on given key.
// If recursive is true, it watches any children and directories under the key, excluding the root key itself.
// pred must be non-nil. Only if pred matches the change, it will be returned.
func (w *watcher) Watch(ctx context.Context, key string, rev int64, recursive bool, pred storage.SelectionPredicate) (watch.Interface, error) {
	// TODO: support rev != 0. REST.Watch makes a client that may have missed events list again.
	if rev != 0 {
		klog.V(4).Infof("watch %s from revision %v replays all objects", key, rev)
		rev = 0
	}
	wc := w.createWatchChan(ctx, key, rev, recursive, pred)
	// Take events before reading the rows, or a delete between the two would be lost. Revision 0,
	// of an empty store, would turn the resourceVersion check of the events off.
	events := w.client.Watch(wc.ctx, key, max(w.client.GetRevision(), 1))
	go wc.run(events)
	return wc, nil
}

func (w *watcher) createWatchChan(ctx context.Context, key string, rev int64, recursive bool, pred storage.SelectionPredicate) *watchChan {
	wc := &watchChan{
		watcher:           w,
		key:               key,
		initialRev:        rev,
		recursive:         recursive,
		internalPred:      pred,
		incomingEventChan: make(chan *watch.Event, incomingBufSize),
		resultChan:        make(chan watch.Event, outgoingBufSize),
		errChan:           make(chan error, 1),
		added:             make(map[string]bool),
		replayed:          make(map[string]runtime.Object),
	}
	if pred.Empty() {
		// The filter doesn't filter out any object.
		wc.internalPred = storage.Everything
	}
	wc.ctx, wc.cancel = context.WithCancel(ctx)
	return wc
}
func (wc *watchChan) run(events <-chan watch.Event) {
	watchClosedCh := make(chan struct{})
	go wc.startWatching(events, watchClosedCh)

	var resultChanWG sync.WaitGroup
	resultChanWG.Add(1)
	go wc.processEvent(&resultChanWG)

	select {
	case err := <-wc.errChan:
		errResult := transformErrorToEvent(err)
		if errResult != nil {
			// error result is guaranteed to be received by user before closing ResultChan.
			select {
			case wc.resultChan <- *errResult:
			case <-wc.ctx.Done(): // user has given up all results
			}
		}
	case <-watchClosedCh:
	case <-wc.ctx.Done(): // user cancel
	}

	// We use wc.ctx to reap all goroutines. Under whatever condition, we should stop them all.
	// It's fine to double cancel.
	wc.cancel()

	// we need to wait until resultChan wouldn't be used anymore
	resultChanWG.Wait()
	close(wc.resultChan)
}

func (wc *watchChan) Stop() {
	applicationID := util.ApplicationIDValue(wc.ctx)
	if len(applicationID) != 0 {
		agent.DefaultAgent.CloseApplication(applicationID)
	}
	wc.cancel()
}

func (wc *watchChan) ResultChan() <-chan watch.Event {
	return wc.resultChan
}

// sync tries to retrieve existing data and send them to process.
// The revision to watch will be set to the revision in response.
// All events sent will have isCreated=true
func (wc *watchChan) sync() error {
	switch wc.recursive {
	case true: /*list*/
		resp, err := wc.watcher.client.List(context.TODO(), wc.key)
		if err != nil {
			return err
		}
		for _, kv := range *resp.Kvs {
			event, err := wc.parseMeta(&kv)
			if err != nil {
				klog.Errorf("parse meta failed, %v", err)
				continue
			}
			wc.sendEvent(event)
		}
		wc.initialRev = int64(resp.Revision)
	case false: /*get*/
		resp, err := wc.watcher.client.List(context.TODO(), wc.key)
		if err != nil {
			return err
		}
		if len(*resp.Kvs) > 1 {
			klog.Warningf("get %v obj in key %v", len(*resp.Kvs), wc.key)
		}
		for _, kv := range *resp.Kvs {
			event, err := wc.parseMeta(&kv)
			if err != nil {
				klog.Errorf("parse meta failed, %v", err)
				continue
			}
			wc.sendEvent(event)
		}
		wc.initialRev = int64(resp.Revision)
	}
	klog.Infof("get storage revision:%v", wc.initialRev)
	return nil
}

// parseMeta converts meta data to watch.Event
// and is only called in sync()
func (wc *watchChan) parseMeta(kv *models.MetaV2) (*watch.Event, error) {
	obj, err := runtime.Decode(wc.watcher.codec, []byte(kv.Value))
	if err != nil {
		return nil, err
	}
	if key, err := metaserver.KeyFuncObj(obj); err == nil {
		wc.replayed[key] = obj
	}
	return &watch.Event{
		Type:   watch.Added,
		Object: obj,
	}, nil
}

// logWatchChannelErr checks whether the error is about mvcc revision compaction which is regarded as warning
func logWatchChannelErr(err error) {
	if !strings.Contains(err.Error(), "mvcc: required revision has been compacted") {
		klog.Errorf("watch chan error: %v", err)
	} else {
		klog.Warningf("watch chan error: %v", err)
	}
}

// startWatching does:
// - get current objects if initialRev=0; set initialRev to current rev
// - send events, registered before the objects were read, to process.
func (wc *watchChan) startWatching(events <-chan watch.Event, watchClosedCh chan struct{}) {
	klog.Infof("start watching, rev:%v", wc.initialRev)
	var queued []watch.Event
	if wc.initialRev == 0 {
		synced := make(chan error, 1)
		go func() { synced <- wc.sync() }()
		var err error
		queued, err = queueUntil(synced, events)
		if err != nil {
			klog.Errorf("failed to sync with latest state: %v", err)
			wc.sendError(err)
			// An event waiting for this watch would block all the others.
			for range events {
			}
			return
		}
	}
	for _, e := range wc.newerThanReplayed(queued) {
		wc.sendEvent(&e)
	}
	wc.replayed = nil
	for wres := range events {
		wc.sendEvent(&wres)
	}
	wc.sendError(fmt.Errorf("stop to watch sqlite/meta_v2"))
	close(watchClosedCh)
}

// queueUntil takes the events that come before done, so that a client slow to read the objects
// does not block the events of all the other watches. It returns what done got, or an error if
// too many come.
func queueUntil(done <-chan error, events <-chan watch.Event) ([]watch.Event, error) {
	var queued []watch.Event
	for {
		select {
		case err := <-done:
			return queued, err
		case e, ok := <-events:
			if !ok {
				return queued, <-done
			}
			if len(queued) == maxQueued {
				return nil, fmt.Errorf("%d events came before the client read the objects", maxQueued)
			}
			queued = append(queued, e)
		}
	}
}

// newerThanReplayed returns the last event of each object in queued, without those the replayed
// objects already include. Sent after them, such an event would take the client back: to an
// older object, to a deleted one, or to none when the object was recreated. An object recreated
// under its name is another one, so the DELETED of the old one stays.
func (wc *watchChan) newerThanReplayed(queued []watch.Event) []watch.Event {
	type object struct {
		key string
		uid types.UID
	}
	objects := make([]object, len(queued))
	last := make(map[object]int, len(queued))
	for i, e := range queued {
		key, err := metaserver.KeyFuncObj(e.Object)
		if err != nil {
			continue
		}
		accessor, err := meta.Accessor(e.Object)
		if err != nil {
			continue
		}
		objects[i] = object{key, accessor.GetUID()}
		last[objects[i]] = i
	}
	var newer []watch.Event
	for i, e := range queued {
		if o := objects[i]; o.key == "" || last[o] != i {
			continue
		} else if row, ok := wc.replayed[o.key]; ok && wc.includes(row, e) {
			continue
		}
		newer = append(newer, e)
	}
	return newer
}

// includes reports whether row, a replayed object, was stored after e.
func (wc *watchChan) includes(row runtime.Object, e watch.Event) bool {
	rowMeta, rowErr := meta.Accessor(row)
	obj, err := meta.Accessor(e.Object)
	if rowErr != nil || err != nil {
		return false
	}
	rowRV, rowErr := imitator.Versioner.ParseResourceVersion(rowMeta.GetResourceVersion())
	rv, err := imitator.Versioner.ParseResourceVersion(obj.GetResourceVersion())
	if rowErr != nil || err != nil {
		return false
	}
	if e.Type == watch.Deleted {
		// It can carry the row's own resourceVersion, but then the row was read before it. A
		// recreated object replaces the old one in the client only if the client gets it.
		return rowMeta.GetUID() != obj.GetUID() && rv < rowRV && wc.filter(row)
	}
	return rv <= rowRV
}

// processEvent processes events from etcd watcher and sends results to resultChan.
func (wc *watchChan) processEvent(wg *sync.WaitGroup) {
	defer wg.Done()

	for {
		select {
		case e := <-wc.incomingEventChan:
			var res = e
			key, err := metaserver.KeyFuncObj(e.Object)
			if err != nil {
				klog.Errorf("failed to get key from obj:%v", err)
				continue
			}
			hasBeenAdded := wc.added[key]
			matched := wc.filter(e.Object) //drop if not matched
			switch {
			case hasBeenAdded && !matched:
				// stop to watch this obj because it's field or label are no longer meet the internalPred
				res = &watch.Event{
					Type:   watch.Deleted,
					Object: e.Object,
				}
			case hasBeenAdded && matched:
				//It has been added and is not dropped. Continue
			case !hasBeenAdded && !matched:
				//It has been added and is not dropped. Continue
				klog.V(4).Infof("[apiservelite-watchChan]drop event: %v", e)
				continue
			case !hasBeenAdded && matched && res.Type == watch.Modified:
				//It has not been added but event is modified, force set to add.
				res = &watch.Event{
					Type:   watch.Added,
					Object: e.Object,
				}
			}
			if len(wc.resultChan) == outgoingBufSize {
				klog.V(3).InfoS("Fast watcher, slow processing. Probably caused by slow dispatching events to watchers", "outgoingEvents", outgoingBufSize)
			}
			// If user couldn't receive results fast enough, we also block incoming events from watcher.
			// Because storing events in local will cause more memory usage.
			// The worst case would be closing the fast watcher.
			select {
			case wc.resultChan <- *res:
				if res.Type == watch.Deleted {
					wc.added[key] = false
				} else {
					wc.added[key] = true
				}
			case <-wc.ctx.Done():
				return
			}
		case <-wc.ctx.Done():
			return
		}
	}
}

func (wc *watchChan) filter(obj runtime.Object) bool {
	if wc.internalPred.Empty() {
		return true
	}
	matched, err := wc.internalPred.Matches(obj)
	return err == nil && matched
}

func (wc *watchChan) acceptAll() bool {
	return wc.internalPred.Empty()
}

func transformErrorToEvent(err error) *watch.Event {
	status := apierrors.NewInternalError(err).Status()
	return &watch.Event{
		Type:   watch.Error,
		Object: &status,
	}
}

func (wc *watchChan) sendError(err error) {
	select {
	case wc.errChan <- err:
	case <-wc.ctx.Done():
	}
}

func (wc *watchChan) sendEvent(e *watch.Event) {
	if len(wc.incomingEventChan) == incomingBufSize {
		klog.V(3).InfoS("Fast watcher, slow processing. Probably caused by slow decoding, user not receiving fast, or other processing logic", "incomingEvents", incomingBufSize)
	}
	select {
	case wc.incomingEventChan <- e:
	case <-wc.ctx.Done():
	}
}
