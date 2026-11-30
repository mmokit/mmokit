package service

import (
	"strings"
	"testing"
)

func newKind(name string) Kind {
	return Kind{
		Name:    name,
		Factory: func(*Context) Service { return nil },
	}
}

func TestRegistry_Register_Validates(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(Kind{}); err == nil {
		t.Fatalf("expected error for empty Kind")
	}
	if err := r.Register(Kind{Name: "x"}); err == nil {
		t.Fatalf("expected error for missing Factory")
	}
	good := newKind("chat")
	if err := r.Register(good); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := r.Register(good); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate error, got %v", err)
	}
}

func TestRegistry_SelectKinds(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(newKind("a"))
	_ = r.Register(newKind("b"))
	got, err := r.SelectKinds([]string{"a", "b"})
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2, got %d", len(got))
	}
	if _, err := r.SelectKinds([]string{"a", "missing"}); err == nil {
		t.Fatalf("expected missing-kind error")
	}
}

func TestRegistry_All_OrderedByName(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(newKind("zebra"))
	_ = r.Register(newKind("apple"))
	_ = r.Register(newKind("middle"))
	got := r.All()
	if len(got) != 3 {
		t.Fatalf("want 3, got %d", len(got))
	}
	if got[0].Name != "apple" || got[1].Name != "middle" || got[2].Name != "zebra" {
		t.Fatalf("not sorted: %v %v %v", got[0].Name, got[1].Name, got[2].Name)
	}
}
