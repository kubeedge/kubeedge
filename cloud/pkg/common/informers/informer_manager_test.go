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

package informers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

// TestKubeInformerFactorySetsKind: built-in objects reach the cache with apiVersion and kind
// set, so that nobody writes them into a cached object later.
func TestKubeInformerFactorySetsKind(t *testing.T) {
	stopCh := make(chan struct{})
	defer close(stopCh)

	listed := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "listed", Namespace: "default"}}
	c := kubefake.NewSimpleClientset(listed)
	factory := newKubeInformerFactory(c)
	lister := factory.Core().V1().Secrets().Lister()
	factory.Start(stopCh)
	factory.WaitForCacheSync(stopCh)

	watched := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "watched", Namespace: "default"}}
	_, err := c.CoreV1().Secrets("default").Create(context.Background(), watched, metav1.CreateOptions{})
	require.NoError(t, err)

	for _, name := range []string{"listed", "watched"} {
		var cached *v1.Secret
		require.Eventually(t, func() bool {
			cached, err = lister.Secrets("default").Get(name)
			return err == nil
		}, 5*time.Second, 10*time.Millisecond, name)
		assert.Equal(t, "v1", cached.APIVersion, name)
		assert.Equal(t, "Secret", cached.Kind, name)
	}
}
