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

package imitator

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	edgecorev1alpha2 "github.com/kubeedge/api/apis/componentconfig/edgecore/v1alpha2"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao"
	"github.com/kubeedge/kubeedge/edge/pkg/metamanager/dao/models"
)

// TestMain opens the database once for the package, because dao.Init only opens it on the first call.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "imitator-test")
	if err != nil {
		panic(err)
	}
	dao.Init(filepath.Join(dir, "edgecore.db"), &edgecorev1alpha2.MetaManager{Enable: true})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// newTestImitator returns an imitator on an empty meta_v2 table.
func newTestImitator(t *testing.T) *imitator {
	t.Helper()
	if err := dao.GetDB().Where("1 = 1").Delete(&models.MetaV2{}).Error; err != nil {
		t.Fatal(err)
	}
	return newV2Client().(*imitator)
}

func configMap(uid, rv string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind("ConfigMap")
	obj.SetNamespace("default")
	obj.SetName("settings")
	obj.SetUID(k8stypes.UID(uid))
	obj.SetResourceVersion(rv)
	return obj
}

func storedRows(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := dao.GetDB().Model(&models.MetaV2{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func nextEvent(ch <-chan watch.Event) (watch.Event, bool) {
	select {
	case e := <-ch:
		return e, true
	case <-time.After(time.Second):
		return watch.Event{}, false
	}
}

// The cloud answered that the object is gone: its row goes, and a watch gets DELETED.
func TestDeleteGoneRemovesRow(t *testing.T) {
	s := newTestImitator(t)
	cm := configMap("uid-cm", "10")
	if err := s.InsertOrUpdateObj(context.TODO(), cm); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Watch(ctx, "/core/v1/configmaps/default", 0)

	go s.DeleteGone(cm)

	e, ok := nextEvent(ch)
	if !ok {
		t.Fatal("watch got no event for the object the cloud no longer has")
	}
	if e.Type != watch.Deleted || e.Object.(*unstructured.Unstructured).GetName() != "settings" {
		t.Errorf("event = %s %v, want DELETED of settings", e.Type, e.Object)
	}
	if n := storedRows(t); n != 0 {
		t.Errorf("meta_v2 holds %d rows, want none", n)
	}
}

// The row holds an object recreated under the same name since the edge read the gone one: it stays.
func TestDeleteGoneKeepsOtherUID(t *testing.T) {
	s := newTestImitator(t)
	if err := s.InsertOrUpdateObj(context.TODO(), configMap("uid-new", "30")); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Watch(ctx, "/core/v1/configmaps/default", 0)

	go s.DeleteGone(configMap("uid-old", "10"))

	if e, ok := nextEvent(ch); ok {
		t.Errorf("watch got %s for a gone object of another uid", e.Type)
	}
	if n := storedRows(t); n != 1 {
		t.Errorf("meta_v2 holds %d rows, want the recreated object's row", n)
	}
}

// With no row there is nothing to remove, and no watch is told.
func TestDeleteGoneWithoutRow(t *testing.T) {
	s := newTestImitator(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Watch(ctx, "/core/v1/configmaps/default", 0)

	go s.DeleteGone(configMap("uid-cm", "10"))

	if e, ok := nextEvent(ch); ok {
		t.Errorf("watch got %s with no row to remove", e.Type)
	}
}
