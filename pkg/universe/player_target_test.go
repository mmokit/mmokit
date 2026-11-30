package universe

import (
	"context"
	"testing"

	"github.com/mmokit/mmokit/pkg/cmdsys"
)

func TestResolvePlayerTarget_NotFound(t *testing.T) {
	c := &Process{Cells: map[MeshCellID]*Cell{}}
	env := &cmdsys.Env{Local: &cmdsys.LocalContext{Process: c}}
	target, err := ResolvePlayerTarget(context.Background(), env, "ghost")
	if err != nil {
		t.Fatalf("ResolvePlayerTarget: %v", err)
	}
	if target.Online != nil || target.Offline != nil {
		t.Fatalf("expected NotFound, got Online=%v Offline=%v", target.Online, target.Offline)
	}
	if target.Username != "ghost" {
		t.Fatalf("Username = %q, want ghost", target.Username)
	}
}

func TestResolvePlayerTarget_NilProcess(t *testing.T) {
	env := &cmdsys.Env{Local: &cmdsys.LocalContext{}}
	target, err := ResolvePlayerTarget(context.Background(), env, "alice")
	if err != nil {
		t.Fatalf("ResolvePlayerTarget: %v", err)
	}
	if target.Online != nil || target.Offline != nil {
		t.Fatalf("nil process should return NotFound")
	}
}

func TestResolvePlayerTarget_DirtyMark_AlwaysNonNil(t *testing.T) {
	// ResolvePlayerTarget must never return a PlayerTarget with a nil
	// DirtyMark — handlers call it unconditionally after Offline writes.
	c := &Process{Cells: map[MeshCellID]*Cell{}}
	env := &cmdsys.Env{Local: &cmdsys.LocalContext{Process: c}}
	target, err := ResolvePlayerTarget(context.Background(), env, "ghost")
	if err != nil {
		t.Fatalf("ResolvePlayerTarget: %v", err)
	}
	if target.DirtyMark == nil {
		t.Fatal("DirtyMark must never be nil")
	}
	target.DirtyMark() // must not panic
}
