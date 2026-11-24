package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/argon2"
)

// ArgonParams configures argon2id hashing. Defaults track OWASP 2024.
type ArgonParams struct {
	Memory      uint32 // KiB
	Iterations  uint32
	Parallelism uint8
	SaltLen     uint32
	KeyLen      uint32
}

func DefaultArgonParams() ArgonParams {
	return ArgonParams{Memory: 64 * 1024, Iterations: 3, Parallelism: 4, SaltLen: 16, KeyLen: 32}
}

// ErrArgonBusy is returned by HashPassword and VerifyPassword when every
// argon2id slot stayed busy for argonQueueWait. Callers answer "try again"
// (HTTP 503 with Retry-After), never "wrong password".
var ErrArgonBusy = errors.New("auth: password hashing is saturated; retry shortly")

// argonQueueWait is how long a hash or verify waits for a free argon2id
// slot before giving up with ErrArgonBusy. Long enough to ride out a burst,
// short enough that a flood is shed instead of queued without bound.
const argonQueueWait = 2 * time.Second

// ArgonRetryAfter is the retry hint sent with an ErrArgonBusy rejection.
const ArgonRetryAfter = time.Second

// argonLimiter bounds concurrent argon2id computations. Each one holds
// Memory KiB (64 MiB by default) and Parallelism threads for its duration,
// so an unbounded burst of logins or registrations exhausts memory and CPU
// for the whole process.
type argonLimiter struct {
	slots chan struct{}
}

func newArgonLimiter(n int) *argonLimiter {
	return &argonLimiter{slots: make(chan struct{}, max(1, n))}
}

// do runs fn holding one slot. It waits for a slot until ctx is done and
// then returns ErrArgonBusy without running fn. A free slot is always taken,
// even when ctx is already done.
func (l *argonLimiter) do(ctx context.Context, fn func()) error {
	select {
	case l.slots <- struct{}{}:
	default:
		select {
		case l.slots <- struct{}{}:
		case <-ctx.Done():
			return ErrArgonBusy
		}
	}
	defer func() { <-l.slots }()
	fn()
	return nil
}

// processArgon is the one limiter every argon2id computation in the process
// goes through: the player auth service, the admin login and operator verbs,
// and chat channel passwords all share the same CPU and memory.
var processArgon atomic.Pointer[argonLimiter]

// DefaultArgonConcurrency is the process-wide argon2id bound when none is
// configured: half the scheduler's CPUs, at least one.
func DefaultArgonConcurrency() int { return max(1, runtime.GOMAXPROCS(0)/2) }

// SetArgonConcurrency sets how many argon2id computations may run at once in
// this process (Config.Argon2Concurrency, --argon2-concurrency). n <= 0
// selects DefaultArgonConcurrency. Work already holding a slot finishes
// against the limiter it started on.
func SetArgonConcurrency(n int) {
	if n <= 0 {
		n = DefaultArgonConcurrency()
	}
	processArgon.Store(newArgonLimiter(n))
}

// ArgonConcurrency reports the process-wide argon2id bound in force.
func ArgonConcurrency() int { return cap(argonGate().slots) }

func argonGate() *argonLimiter {
	if l := processArgon.Load(); l != nil {
		return l
	}
	processArgon.CompareAndSwap(nil, newArgonLimiter(DefaultArgonConcurrency()))
	return processArgon.Load()
}

// HashPassword returns the encoded argon2id hash of password. It returns
// ErrArgonBusy when the process-wide argon2id bound stays saturated.
func HashPassword(password string, p ArgonParams) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), argonQueueWait)
	defer cancel()
	return hashPassword(ctx, argonGate(), password, p)
}

func hashPassword(ctx context.Context, l *argonLimiter, password string, p ArgonParams) (string, error) {
	salt := make([]byte, p.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	var hash []byte
	if err := l.do(ctx, func() {
		hash = argon2.IDKey([]byte(password), salt, p.Iterations, p.Memory, p.Parallelism, p.KeyLen)
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.Memory, p.Iterations, p.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// VerifyPassword returns true if the password matches the encoded hash. It
// returns ErrArgonBusy when the process-wide argon2id bound stays saturated.
func VerifyPassword(password, encoded string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), argonQueueWait)
	defer cancel()
	return verifyPassword(ctx, argonGate(), password, encoded)
}

func verifyPassword(ctx context.Context, l *argonLimiter, password, encoded string) (bool, error) {
	p, salt, hash, err := decodeArgon2(encoded)
	if err != nil {
		return false, err
	}
	var cmp []byte
	if err := l.do(ctx, func() {
		cmp = argon2.IDKey([]byte(password), salt, p.Iterations, p.Memory, p.Parallelism, p.KeyLen)
	}); err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(hash, cmp) == 1, nil
}

// PasswordHasher is how the player auth service and the admin login hash
// and verify passwords. Argon2idHasher is the production implementation;
// tests inject a counting fake to check which paths pay for a verify
// without measuring time.
type PasswordHasher interface {
	// Hash returns the encoded hash of password.
	Hash(password string) (string, error)
	// Verify reports whether password matches encoded.
	Verify(password, encoded string) (bool, error)
	// DummyHash returns a fixed encoded hash made with the same parameters
	// as Hash. A login for an unknown user verifies against it, so a
	// lookup miss costs what a wrong password costs.
	DummyHash() (string, error)
	// NeedsRehash reports whether encoded was made with parameters other
	// than the ones Hash uses now.
	NeedsRehash(encoded string) bool
}

// Argon2idHasher is the argon2id PasswordHasher. Every computation goes
// through the process-wide argon2id bound.
type Argon2idHasher struct {
	Params ArgonParams
}

var _ PasswordHasher = Argon2idHasher{}

func (h Argon2idHasher) Hash(password string) (string, error) {
	return HashPassword(password, h.Params)
}

func (h Argon2idHasher) Verify(password, encoded string) (bool, error) {
	return VerifyPassword(password, encoded)
}

func (h Argon2idHasher) DummyHash() (string, error) { return dummyHashFor(h.Params) }

func (h Argon2idHasher) NeedsRehash(encoded string) bool { return !hashUsesParams(encoded, h.Params) }

// dummyHashes caches one dummy hash per parameter set for the life of the
// process, so the not-found path costs one verify, not a hash and a verify.
var dummyHashes sync.Map // ArgonParams -> *dummyHash

type dummyHash struct {
	mu      sync.Mutex
	encoded string
}

// dummyHashFor returns the process's dummy hash for p, computing it on first
// use from a random password nobody knows. A failed computation (ErrArgonBusy
// under load) is not cached, unlike sync.Once, so the next call retries.
func dummyHashFor(p ArgonParams) (string, error) {
	v, _ := dummyHashes.LoadOrStore(p, &dummyHash{})
	d := v.(*dummyHash)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.encoded != "" {
		return d.encoded, nil
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	encoded, err := HashPassword(base64.RawStdEncoding.EncodeToString(secret), p)
	if err != nil {
		return "", err
	}
	d.encoded = encoded
	return encoded, nil
}

// hashUsesParams reports whether encoded was produced with the given params.
func hashUsesParams(encoded string, p ArgonParams) bool {
	got, _, _, err := decodeArgon2(encoded)
	if err != nil {
		return false
	}
	return got == p
}

func decodeArgon2(encoded string) (ArgonParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return ArgonParams{}, nil, nil, errors.New("auth: bad argon2 encoded form")
	}
	var ver int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &ver); err != nil {
		return ArgonParams{}, nil, nil, fmt.Errorf("auth: bad version: %w", err)
	}
	if ver != argon2.Version {
		return ArgonParams{}, nil, nil, fmt.Errorf("auth: argon2 version mismatch: %d", ver)
	}
	var p ArgonParams
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Iterations, &p.Parallelism); err != nil {
		return ArgonParams{}, nil, nil, fmt.Errorf("auth: bad params: %w", err)
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return ArgonParams{}, nil, nil, fmt.Errorf("auth: bad salt: %w", err)
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return ArgonParams{}, nil, nil, fmt.Errorf("auth: bad hash: %w", err)
	}
	p.SaltLen = uint32(len(salt))
	p.KeyLen = uint32(len(hash))
	return p, salt, hash, nil
}
