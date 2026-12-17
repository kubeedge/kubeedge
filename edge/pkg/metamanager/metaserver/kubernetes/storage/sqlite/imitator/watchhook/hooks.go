package watchhook

import (
	"fmt"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/apiserver/pkg/storage"
	"k8s.io/klog/v2"

	"github.com/kubeedge/kubeedge/pkg/metaserver"
)

var (
	hooksLock sync.Mutex
	// hooks is a map from hook.id to hook
	hooks = make(map[string]*WatchHook)
	// deletes counts DELETEDs, for DeletesSeen
	deletes = make(map[deleteScope]uint64)
)

type deleteScope struct {
	gvr       schema.GroupVersionResource
	namespace string
}

func AddHook(hook *WatchHook) error {
	hooksLock.Lock()
	defer hooksLock.Unlock()
	if _, exists := hooks[hook.id]; exists {
		return fmt.Errorf("unable to add hook %v because it was already registered", hook.id)
	}
	hooks[hook.id] = hook
	return nil
}

func DeleteHook(id string) error {
	hooksLock.Lock()
	defer hooksLock.Unlock()
	if _, exists := hooks[id]; exists {
		delete(hooks, id)
		return nil
	}
	return fmt.Errorf("unable to delete %q because it was not registered", id)
}

// countDelete must come before the hooks are read: a watch then gets the event, or sees the count.
func countDelete(gvr schema.GroupVersionResource, namespace string) {
	hooksLock.Lock()
	defer hooksLock.Unlock()
	deletes[deleteScope{gvr, ""}]++
	if namespace != "" {
		deletes[deleteScope{gvr, namespace}]++
	}
}

// DeletesSeen counts the DELETEDs of gvr in namespace, or in all of them if it is empty, since
// edgecore started. If it changed since a client listed, the client may hold a deleted object.
func DeletesSeen(gvr schema.GroupVersionResource, namespace string) uint64 {
	hooksLock.Lock()
	defer hooksLock.Unlock()
	return deletes[deleteScope{gvr, namespace}]
}

// Trigger trigger the corresponding hook to serve watch based on the event passed in
func Trigger(e watch.Event) {
	key, err := metaserver.KeyFuncObj(e.Object)
	if err != nil {
		klog.Errorf("failed to get key, %v", err)
		return
	}
	gvr, ns, name := metaserver.ParseKey(key)
	if e.Type == watch.Deleted {
		countDelete(gvr, ns)
	}
	// Copy the hooks, because Do must not run under hooksLock: Stop takes the hook's
	// lock and then hooksLock.
	hooksLock.Lock()
	snapshot := make([]*WatchHook, 0, len(hooks))
	for _, hook := range hooks {
		snapshot = append(snapshot, hook)
	}
	hooksLock.Unlock()
	for _, hook := range snapshot {
		compGVR, compNS, compName, compRev := true, true, true, true
		if !hook.GetGVR().Empty() {
			compGVR = hook.GetGVR() == gvr
		}
		if hook.GetNamespace() != "" {
			compNS = hook.GetNamespace() == ns
		}
		if hook.GetName() != "" {
			compName = hook.GetName() == name
		}
		if hook.GetResourceVersion() != 0 {
			accessor, err := meta.Accessor(e.Object)
			if err != nil {
				klog.Errorf("failed to get accessor, %v", err)
				return
			}
			rev, err := storage.APIObjectVersioner{}.ParseResourceVersion(accessor.GetResourceVersion())
			if err != nil {
				klog.Errorf("failed to parse resource version, %v", err)
				return
			}
			compRev = hook.GetResourceVersion() < rev
		}
		if compGVR && compNS && compName && compRev {
			err = hook.Do(e)
			if err != nil {
				klog.Errorf("failed to operate event, %v", err)
				return
			}
		}
	}
}
