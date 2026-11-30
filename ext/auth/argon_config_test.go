package auth_test

import (
	"testing"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/ext/auth/authtest"
)

// TestRegister_Argon2ConcurrencySetsProcessBound: Config.Argon2Concurrency
// (--argon2-concurrency) reaches the process-wide argon2id limiter through
// Register, and zero leaves it alone.
func TestRegister_Argon2ConcurrencySetsProcessBound(t *testing.T) {
	t.Cleanup(func() { auth.SetArgonConcurrency(0) })

	register := func(n int) {
		t.Helper()
		p := mmokit.New(mmokit.Config{Mode: "all", Argon2Concurrency: n})
		if err := auth.Register(p, auth.ServiceOpts{Repository: authtest.NewMock()}); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	register(3)
	if got := auth.ArgonConcurrency(); got != 3 {
		t.Fatalf("argon2id bound = %d after Argon2Concurrency: 3", got)
	}
	register(0)
	if got := auth.ArgonConcurrency(); got != 3 {
		t.Fatalf("argon2id bound = %d after a zero Argon2Concurrency, want 3 kept", got)
	}
	auth.SetArgonConcurrency(0)
	if got, want := auth.ArgonConcurrency(), auth.DefaultArgonConcurrency(); got != want {
		t.Fatalf("argon2id bound = %d after reset, want default %d", got, want)
	}
}
