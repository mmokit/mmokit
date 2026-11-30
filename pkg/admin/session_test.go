package admin

import (
	"testing"
	"time"
)

func TestMemorySessionStore_CreateLookup(t *testing.T) {
	t.Parallel()
	s := NewMemorySessionStore()
	rec := SessionRecord{
		Username:  "josh",
		Grants:    []string{"*.*"},
		IP:        "127.0.0.1",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	token, hash, err := s.Create(rec)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" || len(hash) == 0 {
		t.Fatal("empty token or hash")
	}
	got, ok := s.Lookup(hash)
	if !ok {
		t.Fatal("lookup failed")
	}
	if got.Username != "josh" {
		t.Fatalf("user mismatch: %q", got.Username)
	}
}

func TestMemorySessionStore_Expired(t *testing.T) {
	t.Parallel()
	s := NewMemorySessionStore()
	rec := SessionRecord{Username: "x", ExpiresAt: time.Now().Add(-time.Second)}
	_, hash, _ := s.Create(rec)
	if _, ok := s.Lookup(hash); ok {
		t.Fatal("expired session looked up successfully")
	}
}

func TestMemorySessionStore_DeleteExpired(t *testing.T) {
	t.Parallel()
	s := NewMemorySessionStore()
	old := SessionRecord{Username: "old", ExpiresAt: time.Now().Add(-time.Hour)}
	cur := SessionRecord{Username: "cur", ExpiresAt: time.Now().Add(time.Hour)}
	_, hOld, _ := s.Create(old)
	_, hCur, _ := s.Create(cur)
	if n, err := s.DeleteExpired(); err != nil || n != 1 {
		t.Fatalf("DeleteExpired = %d, %v; want 1, nil", n, err)
	}
	if _, ok := s.Lookup(hOld); ok {
		t.Fatal("old still present")
	}
	if _, ok := s.Lookup(hCur); !ok {
		t.Fatal("cur missing")
	}
}

func TestMemorySessionStore_DeleteByUsername(t *testing.T) {
	t.Parallel()
	s := NewMemorySessionStore()
	exp := time.Now().Add(time.Hour)
	_, h1, _ := s.Create(SessionRecord{Username: "alice", ExpiresAt: exp})
	_, h2, _ := s.Create(SessionRecord{Username: "Alice", ExpiresAt: exp})
	_, hBob, _ := s.Create(SessionRecord{Username: "bob", ExpiresAt: exp})
	if n, err := s.DeleteByUsername("alice"); err != nil || n != 2 {
		t.Fatalf("DeleteByUsername = %d, %v; want 2, nil", n, err)
	}
	for _, h := range [][]byte{h1, h2} {
		if _, ok := s.Lookup(h); ok {
			t.Error("alice session survived DeleteByUsername")
		}
	}
	if _, ok := s.Lookup(hBob); !ok {
		t.Error("DeleteByUsername removed another operator's session")
	}
}

// TestMemorySessionStore_Ended: the channel closes when the record leaves
// the store by any Delete method, and is closed already for an unknown hash.
func TestMemorySessionStore_Ended(t *testing.T) {
	t.Parallel()
	m := NewMemorySessionStore()
	open := func(user string, ttl time.Duration) []byte {
		_, h, err := m.Create(SessionRecord{Username: user, ExpiresAt: time.Now().Add(ttl)})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	isClosed := func(c <-chan struct{}) bool {
		select {
		case <-c:
			return true
		default:
			return false
		}
	}
	if !isClosed(m.Ended([]byte("unknown"))) {
		t.Error("Ended(unknown) is open")
	}
	a, b, c, live := open("a", time.Hour), open("b", time.Hour), open("c", -time.Second), open("d", time.Hour)
	ea, eb, ec, elive := m.Ended(a), m.Ended(b), m.Ended(c), m.Ended(live)
	if isClosed(ea) || isClosed(elive) {
		t.Fatal("Ended closed for a live record")
	}
	_ = m.Delete(a)
	_, _ = m.DeleteByUsername("B")
	_, _ = m.DeleteExpired()
	for name, ch := range map[string]<-chan struct{}{"Delete": ea, "DeleteByUsername": eb, "DeleteExpired": ec} {
		if !isClosed(ch) {
			t.Errorf("Ended not closed after %s", name)
		}
	}
	if isClosed(elive) {
		t.Error("Ended closed for a record nothing removed")
	}
}
