package application

import (
	"fmt"
	"io"
	"testing"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/klog/v2"
)

// BenchmarkDispatchEvents measures sending one EndpointSlice update with 100
// endpoints to 100 listeners.
func BenchmarkDispatchEvents(b *testing.B) {
	defer klog.CaptureState().Restore()
	klog.LogToStderr(false)
	klog.SetOutput(io.Discard)

	slice := &discoveryv1.EndpointSlice{
		TypeMeta:    metav1.TypeMeta{APIVersion: "discovery.k8s.io/v1", Kind: "EndpointSlice"},
		ObjectMeta:  metav1.ObjectMeta{Name: "svc-abcde", Namespace: "default", ResourceVersion: "1"},
		AddressType: discoveryv1.AddressTypeIPv4,
	}
	for i := 0; i < 100; i++ {
		ready, node := true, fmt.Sprintf("edge-%d", i)
		slice.Endpoints = append(slice.Endpoints, discoveryv1.Endpoint{
			Addresses:  []string{fmt.Sprintf("10.244.0.%d", i)},
			Conditions: discoveryv1.EndpointConditions{Ready: &ready},
			NodeName:   &node,
		})
	}

	gvr := schema.GroupVersionResource{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}
	h := &CommonResourceEventHandler{
		events:          make(chan watch.Event, 100),
		listenerManager: newListenerManager(),
		messageLayer:    &MockMessageLayer{},
		gvr:             gvr,
	}
	for i := 0; i < 100; i++ {
		h.listenerManager.AddListener(NewSelectorListener(
			fmt.Sprintf("id-%d", i), fmt.Sprintf("edge-%d", i), gvr, NewSelector("", "")))
	}

	b.ReportAllocs()
	b.ResetTimer()
	go func() {
		for i := 0; i < b.N; i++ {
			h.events <- watch.Event{Type: watch.Modified, Object: slice}
		}
		close(h.events)
	}()
	h.dispatchEvents()
}
