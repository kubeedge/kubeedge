package handlerfactory

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/watch"
	genericapifilters "k8s.io/apiserver/pkg/endpoints/filters"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	watchtools "k8s.io/client-go/tools/watch"

	beehiveContext "github.com/kubeedge/beehive/pkg/core/context"
	"github.com/kubeedge/beehive/pkg/core/model"
	connect "github.com/kubeedge/kubeedge/edge/pkg/common/cloudconnection"
	"github.com/kubeedge/kubeedge/pkg/metaserver"
)

// client-go must read the event that tells it to list again: a typed client, as Prometheus has,
// decodes it, and a RetryWatcher stops instead of reopening the watch for good.
func TestReopenedWatchExpiresOverHTTP(t *testing.T) {
	patches := gomonkey.NewPatches()
	defer patches.Reset()
	patches.ApplyFunc(connect.IsConnected, func() bool { return true }).
		ApplyFunc(beehiveContext.SendSync, func(string, model.Message, time.Duration) (model.Message, error) {
			content, err := json.Marshal(metaserver.Application{
				Status:   metaserver.Approved,
				RespBody: []byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"100"},"items":[]}`),
			})
			return model.Message{Content: content}, err
		})
	server := httptest.NewServer(genericapifilters.WithRequestInfo(NewFactory().List(), &request.RequestInfoFactory{
		APIPrefixes:          sets.NewString("api", "apis"),
		GrouplessAPIPrefixes: sets.NewString("api"),
	}))
	defer server.Close()
	pods := kubernetes.NewForConfigOrDie(&rest.Config{Host: server.URL}).CoreV1().Pods("default")

	w, err := pods.Watch(context.Background(), metav1.ListOptions{ResourceVersion: "90"})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	expectExpired(t, w)

	retry, err := watchtools.NewRetryWatcher("90", &cache.ListWatch{
		WatchFunc: func(o metav1.ListOptions) (watch.Interface, error) {
			return pods.Watch(context.Background(), o)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer retry.Stop()
	expectExpired(t, retry)
	select {
	case <-retry.Done():
	case <-time.After(5 * time.Second):
		t.Error("RetryWatcher goes on")
	}
}

func expectExpired(t *testing.T, w watch.Interface) {
	t.Helper()
	select {
	case e := <-w.ResultChan():
		if e.Type != watch.Error || !apierrors.IsResourceExpired(apierrors.FromObject(e.Object)) {
			t.Fatalf("event is %v %+v, want ERROR Expired", e.Type, e.Object)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
}
