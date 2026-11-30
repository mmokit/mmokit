package admin

import (
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/mmokit/mmokit/pkg/services/auth"
)

// MemorySessionStore is the default SessionStore. Keyed by hex-encoded
// HashToken bytes.
type MemorySessionStore struct {
	mu      sync.RWMutex
	records map[string]SessionRecord
	// ended holds the channel Ended handed out per key, closed and removed
	// when the record is removed.
	ended map[string]chan struct{}
}

func NewMemorySessionStore() *MemorySessionStore {
	return &MemorySessionStore{
		records: make(map[string]SessionRecord),
		ended:   make(map[string]chan struct{}),
	}
}

// closedChan is what Ended returns for a record that does not exist.
var closedChan = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func (m *MemorySessionStore) Ended(hash []byte) <-chan struct{} {
	key := hex.EncodeToString(hash)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.records[key]; !ok {
		return closedChan
	}
	ch, ok := m.ended[key]
	if !ok {
		ch = make(chan struct{})
		m.ended[key] = ch
	}
	return ch
}

// removeLocked deletes the record under key and closes its Ended channel.
// The caller holds m.mu.
func (m *MemorySessionStore) removeLocked(key string) {
	delete(m.records, key)
	if ch, ok := m.ended[key]; ok {
		close(ch)
		delete(m.ended, key)
	}
}

func (m *MemorySessionStore) Create(rec SessionRecord) (string, []byte, error) {
	token, hash, err := auth.NewToken()
	if err != nil {
		return "", nil, err
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now()
	}
	if rec.LastSeenAt.IsZero() {
		rec.LastSeenAt = rec.CreatedAt
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[hex.EncodeToString(hash)] = rec
	return token, hash, nil
}

func (m *MemorySessionStore) Lookup(hash []byte) (SessionRecord, bool) {
	m.mu.RLock()
	rec, ok := m.records[hex.EncodeToString(hash)]
	m.mu.RUnlock()
	if !ok {
		return SessionRecord{}, false
	}
	if time.Now().After(rec.ExpiresAt) {
		return SessionRecord{}, false
	}
	return rec, true
}

func (m *MemorySessionStore) Touch(hash []byte, slidingTTL time.Duration) error {
	key := hex.EncodeToString(hash)
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.records[key]
	if !ok {
		return nil
	}
	rec.LastSeenAt = time.Now()
	if slidingTTL > 0 {
		newExp := time.Now().Add(slidingTTL)
		if newExp.After(rec.ExpiresAt) {
			rec.ExpiresAt = newExp
		}
	}
	m.records[key] = rec
	return nil
}

func (m *MemorySessionStore) Delete(hash []byte) error {
	m.mu.Lock()
	m.removeLocked(hex.EncodeToString(hash))
	m.mu.Unlock()
	return nil
}

func (m *MemorySessionStore) DeleteByUsername(username string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k, rec := range m.records {
		if strings.EqualFold(rec.Username, username) {
			m.removeLocked(k)
			n++
		}
	}
	return n, nil
}

func (m *MemorySessionStore) DeleteExpired() (int, error) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for k, rec := range m.records {
		if now.After(rec.ExpiresAt) {
			m.removeLocked(k)
			n++
		}
	}
	return n, nil
}
