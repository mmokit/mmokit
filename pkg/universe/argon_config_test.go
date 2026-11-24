package universe

import (
	"testing"

	"github.com/mmokit/mmokit/pkg/services/auth"
)

// TestNew_Argon2ConcurrencySetsProcessBound: Config.Argon2Concurrency
// (--argon2-concurrency) reaches the process-wide argon2id limiter, and zero
// leaves it alone.
func TestNew_Argon2ConcurrencySetsProcessBound(t *testing.T) {
	t.Cleanup(func() { auth.SetArgonConcurrency(0) })

	New(Config{Mode: "all", Argon2Concurrency: 3})
	if got := auth.ArgonConcurrency(); got != 3 {
		t.Fatalf("argon2id bound = %d after Argon2Concurrency: 3", got)
	}
	New(Config{Mode: "all"})
	if got := auth.ArgonConcurrency(); got != 3 {
		t.Fatalf("argon2id bound = %d after a zero Argon2Concurrency, want 3 kept", got)
	}
	auth.SetArgonConcurrency(0)
	if got, want := auth.ArgonConcurrency(), auth.DefaultArgonConcurrency(); got != want {
		t.Fatalf("argon2id bound = %d after reset, want default %d", got, want)
	}
}
