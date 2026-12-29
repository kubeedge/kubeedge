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

package context

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/kubernetes/cmd/kubeadm/app/constants"

	"github.com/kubeedge/beehive/pkg/core/model"
)

func TestWithEdgeNode(t *testing.T) {
	tests := []struct {
		name   string
		nodeID string
	}{
		{
			name:   "regular node ID",
			nodeID: "edge-1",
		},
		{
			name:   "empty node ID",
			nodeID: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := WithEdgeNode(context.Background(), tt.nodeID)

			assert.Equal(t, constants.NodesUserPrefix+tt.nodeID, ctx.Value(authenticationv1.ImpersonateUserHeader))
			assert.Equal(t, constants.NodesGroup, ctx.Value(authenticationv1.ImpersonateGroupHeader))
		})
	}
}

func TestFromMessage(t *testing.T) {
	tests := []struct {
		name         string
		resource     string
		expectNode   bool
		expectedUser string
	}{
		{
			name:         "node resource with node ID sets node user",
			resource:     "node/edge-1/default/pod/test-pod",
			expectNode:   true,
			expectedUser: constants.NodesUserPrefix + "edge-1",
		},
		{
			name:       "only node token does not set node user",
			resource:   "node",
			expectNode: false,
		},
		{
			name:       "non-node resource does not set node user",
			resource:   "pod/edge-1",
			expectNode: false,
		},
		{
			name:       "empty resource does not set node user",
			resource:   "",
			expectNode: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := model.Message{
				Router: model.MessageRoute{Resource: tt.resource},
			}

			ctx := FromMessage(context.Background(), msg)

			if tt.expectNode {
				assert.Equal(t, tt.expectedUser, ctx.Value(authenticationv1.ImpersonateUserHeader))
				assert.Equal(t, constants.NodesGroup, ctx.Value(authenticationv1.ImpersonateGroupHeader))
			} else {
				assert.Nil(t, ctx.Value(authenticationv1.ImpersonateUserHeader))
				assert.Nil(t, ctx.Value(authenticationv1.ImpersonateGroupHeader))
			}
		})
	}
}
