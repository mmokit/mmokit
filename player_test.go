package mmokit

import (
	"testing"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/engine"
)

func TestPlayer_Identity(t *testing.T) {
	sess := &engine.PlayerSession{
		ID:       42,
		ConnID:   7,
		Username: "alice",
		State:    engine.StateActive,
		Entity:   ecs.Entity{},
	}
	p := newPlayer(nil, nil, sess)

	if got := p.Username(); got != "alice" {
		t.Errorf("Username() = %q, want alice", got)
	}
	if got := p.ConnID(); got != 7 {
		t.Errorf("ConnID() = %d, want 7", got)
	}
	if got := p.State(); got != engine.StateActive {
		t.Errorf("State() = %v, want StateActive", got)
	}
}

func TestPlayer_NetIDZeroWhenNoEntity(t *testing.T) {
	sess := &engine.PlayerSession{Username: "bob", Entity: ecs.Entity{}}
	p := newPlayer(nil, nil, sess)

	if got := p.NetID(); got != 0 {
		t.Errorf("NetID() with no entity = %d, want 0", got)
	}
}
