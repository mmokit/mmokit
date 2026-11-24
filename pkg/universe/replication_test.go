package universe

import (
	"testing"

	"github.com/mlange-42/ark/ecs"
)

func TestReplicationRegistry_RegisterAndGet(t *testing.T) {
	reg := NewReplicationRegistry()

	reg.Register(ComponentReplicator{
		Scan: func(_ ecs.Entity) []byte { return nil },
	})
	reg.Register(ComponentReplicator{
		Scan: func(_ ecs.Entity) []byte { return nil },
	})

	if reg.Len() != 2 {
		t.Fatalf("expected 2 replicators, got %d", reg.Len())
	}
	if reg.Get(1) == nil {
		t.Fatal("expected to find replicator with auto-assigned ID 1")
	}
	if reg.Get(2) == nil {
		t.Fatal("expected to find replicator with auto-assigned ID 2")
	}
	if reg.Get(3) != nil {
		t.Fatal("expected nil for unregistered ID 3")
	}
	if len(reg.All()) != 2 {
		t.Fatalf("expected All() to return 2, got %d", len(reg.All()))
	}
}
