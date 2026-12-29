package store

import (
	"testing"
	"time"
)

func TestDeleteUnknownModuleReleasesLock(t *testing.T) {
	s := NewPipeStore()
	s.Delete("unknown")

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Add("module", "pipe")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Add blocked after deleting a module that was never added")
	}
	if _, err := s.Get("module"); err != nil {
		t.Errorf("Get() = %v, want the added module", err)
	}
}

func TestDeleteRemovesModuleFromGroups(t *testing.T) {
	s := NewPipeStore()
	s.Add("module", "pipe")
	s.AddGroup("module", "group", "pipe")

	s.Delete("module")

	if _, err := s.Get("module"); err == nil {
		t.Error("Get() found the deleted module")
	}
	if _, exist := s.GetGroup("group")["module"]; exist {
		t.Error("the deleted module is still in its group")
	}
}
