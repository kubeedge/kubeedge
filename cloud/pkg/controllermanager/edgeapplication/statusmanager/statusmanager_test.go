/*
Copyright 2026 The KubeEdge Authors.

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

package statusmanager

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/event"

	appsv1alpha1 "github.com/kubeedge/api/apis/apps/v1alpha1"
)

func TestStartToWatchAfterCancel(t *testing.T) {
	testScheme := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(testScheme))
	require.NoError(t, appsv1alpha1.AddToScheme(testScheme))

	// No API server listens on this host and the manager is never started, so
	// the status controllers only wait for the cache until they are cancelled.
	mgr, err := controllerruntime.NewManager(&rest.Config{Host: "127.0.0.1:1"}, controllerruntime.Options{
		Scheme: testScheme,
		// Map the kinds of the scheme here, so that the informers are set up
		// without discovering the kinds from an API server.
		MapperProvider: func(_ *rest.Config, _ *http.Client) (meta.RESTMapper, error) {
			mapper := meta.NewDefaultRESTMapper(nil)
			for gvk := range testScheme.AllKnownTypes() {
				mapper.Add(gvk, meta.RESTScopeNamespace)
			}
			return mapper, nil
		},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := NewStatusManager(ctx, mgr, mgr.GetClient(), nil).(*statusManager)
	s.SetReconcileTriggerChan(make(chan event.GenericEvent))
	gvk := appsv1.SchemeGroupVersion.WithKind("Deployment")

	// watchControllersGC cancels the watch of a kind that no EdgeApplication
	// contains any more.
	firstCtx, cancelFirst := context.WithCancel(ctx)
	require.NoError(t, s.startToWatch(firstCtx, gvk))
	cancelFirst()

	// The next EdgeApplication that contains the kind has to get a status
	// controller for it again.
	require.NoError(t, s.startToWatch(ctx, gvk))
}
