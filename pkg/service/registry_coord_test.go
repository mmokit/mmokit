package service

import (
	"strings"
	"testing"
	"time"
)

func ci(kind, id, host string) CoordInstance {
	return CoordInstance{Kind: kind, InstanceID: id, HostID: host, JoinedAt: time.Now()}
}

func TestCoordRegistry_Register_Duplicate(t *testing.T) {
	r := NewCoordRegistry()
	if err := r.Register(ci("echo", "i1", "h")); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(ci("echo", "i1", "h")); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want duplicate error, got %v", err)
	}
}

func TestCoordRegistry_Unregister(t *testing.T) {
	r := NewCoordRegistry()
	_ = r.Register(ci("echo", "i1", "h-a"))
	_ = r.Register(ci("echo", "i2", "h-b"))
	r.Unregister("i1")
	if got := r.InstancesOfKind("echo"); len(got) != 1 || got[0].InstanceID != "i2" {
		t.Fatalf("want only i2, got %+v", got)
	}
	r.Unregister("i2")
	if got := r.Kinds(); len(got) != 0 {
		t.Fatalf("kind survived its last instance: %v", got)
	}
	r.Unregister("unknown") // idempotent
}

func TestCoordRegistry_UnregisterByHost(t *testing.T) {
	r := NewCoordRegistry()
	_ = r.Register(ci("echo", "i1", "host-a"))
	_ = r.Register(ci("echo", "i2", "host-b"))
	r.UnregisterByHost("host-a")
	if got := r.InstancesOfKind("echo"); len(got) != 1 || got[0].InstanceID != "i2" {
		t.Fatalf("want only i2, got %+v", got)
	}
}

func TestCoordRegistry_Snapshot_SortedAndEpochBumps(t *testing.T) {
	r := NewCoordRegistry()
	e0 := r.Epoch()
	_ = r.Register(ci("z", "z-i", "h"))
	_ = r.Register(ci("a", "a-i", "h"))
	if r.Epoch() <= e0 {
		t.Fatalf("expected epoch bump")
	}
	got := r.Snapshot()
	if len(got) != 2 || got[0].Kind != "a" || got[1].Kind != "z" {
		t.Fatalf("expected sorted by kind, got %+v", got)
	}
}

func TestCoordRegistry_Kinds_Sorted(t *testing.T) {
	r := NewCoordRegistry()
	_ = r.Register(ci("zebra", "z", "h"))
	_ = r.Register(ci("apple", "a", "h"))
	got := r.Kinds()
	if len(got) != 2 || got[0] != "apple" || got[1] != "zebra" {
		t.Fatalf("want [apple zebra], got %v", got)
	}
}
