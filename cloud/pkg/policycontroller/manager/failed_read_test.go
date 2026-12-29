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

package controller

import (
	"context"
	"testing"

	v1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	policyv1alpha1 "github.com/kubeedge/api/apis/policy/v1alpha1"
	"github.com/kubeedge/beehive/pkg/core/model"
	commonconstants "github.com/kubeedge/kubeedge/common/constants"
)

type recordingLayer struct{ sent []string }

func (r *recordingLayer) Send(m model.Message) error {
	r.sent = append(r.sent, m.GetOperation()+" "+m.GetResource())
	return nil
}
func (r *recordingLayer) Receive() (model.Message, error) { return model.Message{}, nil }
func (r *recordingLayer) Response(model.Message) error    { return nil }

// A failed API read must not remove a ServiceAccountAccess from a node, nor take
// rules away from it. Nothing is sent, and the reconcile is retried.
func TestFailedReadSendsNothing(t *testing.T) {
	s := runtime.NewScheme()
	_ = v1.AddToScheme(s)
	_ = rbacv1.AddToScheme(s)
	_ = policyv1alpha1.AddToScheme(s)

	tests := []struct {
		name     string
		failRead func(obj client.Object) bool
		failList func(list client.ObjectList) bool
	}{
		{name: "nodes", failList: func(list client.ObjectList) bool {
			_, ok := list.(*v1.NodeList)
			return ok
		}},
		{name: "clusterrole", failRead: func(obj client.Object) bool {
			_, ok := obj.(*rbacv1.ClusterRole)
			return ok
		}},
		{name: "clusterrolebindings", failList: func(list client.ObjectList) bool {
			_, ok := list.(*rbacv1.ClusterRoleBindingList)
			return ok
		}},
		{name: "rolebindings", failList: func(list client.ObjectList) bool {
			_, ok := list.(*rbacv1.RoleBindingList)
			return ok
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			node := func(name string) *v1.Node {
				return &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{commonconstants.EdgeNodeRoleKey: ""}}}
			}
			pod := func(nodeName string) *v1.Pod {
				return &v1.Pod{
					ObjectMeta: metav1.ObjectMeta{Name: "coredns-" + nodeName, Namespace: "kube-system"},
					Spec:       v1.PodSpec{NodeName: nodeName, ServiceAccountName: "coredns-edge"},
				}
			}
			sa := &v1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "coredns-edge", Namespace: "kube-system"}}
			clusterRole := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "coredns-edge"}}
			clusterRoleBinding := &rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: "coredns-edge"},
				Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: sa.Name, Namespace: sa.Namespace}},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: clusterRole.Name},
			}
			saa := &policyv1alpha1.ServiceAccountAccess{
				ObjectMeta: metav1.ObjectMeta{Name: "coredns-edge", Namespace: "kube-system", UID: "ad131eeb"},
				Spec:       policyv1alpha1.AccessSpec{ServiceAccount: *sa},
			}

			broken := false
			unauthorized := apierrors.NewUnauthorized("Unauthorized")
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(saa).
				WithObjects(node("edge-0001"), node("edge-0002"), pod("edge-0001"), pod("edge-0002"),
					sa, clusterRole, clusterRoleBinding, saa).
				WithIndex(&v1.Pod{}, "spec.serviceAccountName", func(o client.Object) []string {
					return []string{o.(*v1.Pod).Spec.ServiceAccountName}
				}).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if broken && test.failRead != nil && test.failRead(obj) {
							return unauthorized
						}
						return cl.Get(ctx, key, obj, opts...)
					},
					List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if broken && test.failList != nil && test.failList(list) {
							return unauthorized
						}
						return cl.List(ctx, list, opts...)
					},
				}).Build()
			layer := &recordingLayer{}
			ctr := &Controller{Client: c, Reader: c, MessageLayer: layer}
			req := controllerruntime.Request{NamespacedName: client.ObjectKeyFromObject(saa)}
			stored := func() *policyv1alpha1.ServiceAccountAccess {
				acc := &policyv1alpha1.ServiceAccountAccess{}
				if err := c.Get(context.Background(), req.NamespacedName, acc); err != nil {
					t.Fatal(err)
				}
				return acc
			}

			// Bring the object to its normal state: both nodes and the binding are recorded.
			if _, err := ctr.Reconcile(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			before := stored()
			if len(before.Status.NodeList) != 2 || len(before.Spec.AccessClusterRoleBinding) != 1 {
				t.Fatalf("unexpected start: nodes %v, %d bindings", before.Status.NodeList, len(before.Spec.AccessClusterRoleBinding))
			}

			broken, layer.sent = true, nil
			if _, err := ctr.Reconcile(context.Background(), req); err == nil {
				t.Error("the failed read must be returned, so that the reconcile is retried")
			}
			if len(layer.sent) != 0 {
				t.Errorf("sent after a failed read: %q", layer.sent)
			}
			if after := stored(); after.ResourceVersion != before.ResourceVersion {
				t.Errorf("object changed after a failed read: %+v", after)
			}
			if !ctr.filterObject(context.Background(), pod("edge-0002")) {
				t.Error("the pod event must reach the reconcile")
			}
		})
	}
}

// A pod event that the filter let through must not create an object for a pod on a cloud node, and
// must still reach the existing object when the list fails.
func TestMapPodEventOnFailedRead(t *testing.T) {
	s := runtime.NewScheme()
	_ = v1.AddToScheme(s)
	_ = policyv1alpha1.AddToScheme(s)
	unauthorized := apierrors.NewUnauthorized("Unauthorized")
	pod := &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "ns"},
		Spec:       v1.PodSpec{NodeName: "node", ServiceAccountName: "sa"},
	}
	tests := []struct {
		name         string
		nodeLabels   map[string]string
		nodeErr      error
		listErr      error
		wantRequests int
		wantObjects  int
	}{
		{name: "edge node", nodeLabels: map[string]string{commonconstants.EdgeNodeRoleKey: ""}, wantObjects: 1},
		{name: "cloud node"},
		{name: "node read fails", nodeErr: unauthorized},
		{name: "list fails", listErr: unauthorized, wantRequests: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			broken := true
			c := fake.NewClientBuilder().WithScheme(s).
				WithObjects(&v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node", Labels: test.nodeLabels}}).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						_, isNodes := list.(*v1.NodeList)
						if isNodes && test.nodeErr != nil {
							return test.nodeErr
						}
						if broken && !isNodes && test.listErr != nil {
							return test.listErr
						}
						return cl.List(ctx, list, opts...)
					},
				}).Build()
			ctr := &Controller{Client: c, Reader: c}

			requests := ctr.mapObjectFunc(context.Background(), pod)
			if len(requests) != test.wantRequests {
				t.Errorf("requests %v, want %d", requests, test.wantRequests)
			}
			for _, request := range requests {
				if request.Namespace != "ns" || request.Name != "sa" {
					t.Errorf("request for %s, want ns/sa", request)
				}
			}
			broken = false
			list := &policyv1alpha1.ServiceAccountAccessList{}
			if err := c.List(context.Background(), list); err != nil {
				t.Fatal(err)
			}
			if len(list.Items) != test.wantObjects {
				t.Errorf("%d objects, want %d", len(list.Items), test.wantObjects)
			}
		})
	}
}
