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

package client

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestCreateNamespaceIfNeeded(t *testing.T) {
	const nsName = "test-ns"
	createErr := errors.New("namespace creation error")

	tests := []struct {
		name          string
		existingObjs  []runtime.Object
		getReaction   k8stesting.ReactionFunc
		createReact   k8stesting.ReactionFunc
		expectedErr   error
		expectCreate  bool
		expectNsExist bool
	}{
		{
			name: "namespace already exists",
			existingObjs: []runtime.Object{
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}},
			},
			expectedErr:   nil,
			expectCreate:  false,
			expectNsExist: true,
		},
		{
			name:          "namespace missing is created",
			expectedErr:   nil,
			expectCreate:  true,
			expectNsExist: true,
		},
		{
			// Any Get error falls through to Create, so a non-NotFound
			// Get error is not returned when Create succeeds.
			name: "get fails with non-NotFound error still creates namespace",
			getReaction: func(action k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("internal get error")
			},
			expectedErr:   nil,
			expectCreate:  true,
			expectNsExist: true,
		},
		{
			name: "create returns AlreadyExists is ignored",
			createReact: func(action k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, k8serrors.NewAlreadyExists(schema.GroupResource{Resource: "namespaces"}, nsName)
			},
			expectedErr:   nil,
			expectCreate:  true,
			expectNsExist: false,
		},
		{
			name: "create returns other error",
			createReact: func(action k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, createErr
			},
			expectedErr:   createErr,
			expectCreate:  true,
			expectNsExist: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := setupFakeClient(tt.existingObjs...)
			fakeClient := client.(*fake.Clientset)
			if tt.getReaction != nil {
				fakeClient.PrependReactor("get", "namespaces", tt.getReaction)
			}
			if tt.createReact != nil {
				fakeClient.PrependReactor("create", "namespaces", tt.createReact)
			}
			cleanup := mockGetKubeClient(client)
			defer cleanup()

			err := CreateNamespaceIfNeeded(context.Background(), nsName)

			if tt.expectedErr != nil {
				assert.ErrorIs(t, err, tt.expectedErr)
			} else {
				assert.NoError(t, err)
			}

			created := false
			for _, action := range fakeClient.Actions() {
				if action.Matches("create", "namespaces") {
					created = true
				}
			}
			assert.Equal(t, tt.expectCreate, created)

			_, getErr := fakeClient.Tracker().Get(corev1.SchemeGroupVersion.WithResource("namespaces"), "", nsName)
			if tt.expectNsExist {
				assert.NoError(t, getErr)
			} else {
				assert.True(t, k8serrors.IsNotFound(getErr), "expected namespace to be absent, got: %v", getErr)
			}
		})
	}
}
