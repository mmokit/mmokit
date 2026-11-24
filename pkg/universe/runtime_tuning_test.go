package universe

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// TestDefaultMemoryLimitFromCgroup pins MOD-0.28: with no GOMEMLIMIT in the
// environment and a numeric cgroup v2 memory.max, the process soft memory
// limit defaults to 80% of the cgroup limit; an explicit GOMEMLIMIT wins, and
// an unlimited or missing cgroup leaves the runtime default alone.
func TestDefaultMemoryLimitFromCgroup(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	noEnv := func(string) string { return "" }
	const gib = int64(1) << 30

	cases := []struct {
		name      string
		path      string
		getenv    func(string) string
		wantSet   bool
		wantLimit int64
	}{
		{"numeric cgroup limit", write("limited", "4294967296\n"), noEnv, true, 4 * gib * 8 / 10},
		{"unlimited cgroup", write("unlimited", "max\n"), noEnv, false, 0},
		{"no cgroup file", filepath.Join(dir, "absent"), noEnv, false, 0},
		{"GOMEMLIMIT set in the environment wins", write("limited2", "4294967296\n"),
			func(k string) string {
				if k == "GOMEMLIMIT" {
					return "1GiB"
				}
				return ""
			}, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			debug.SetMemoryLimit(prev)
			limit, set := applyDefaultMemoryLimit(tc.getenv, tc.path)
			if set != tc.wantSet {
				t.Fatalf("applied = %v, want %v", set, tc.wantSet)
			}
			if !set {
				if got := debug.SetMemoryLimit(-1); got != prev {
					t.Errorf("runtime memory limit changed to %d although nothing was applied", got)
				}
				return
			}
			if limit != tc.wantLimit {
				t.Errorf("limit = %d, want %d (80%% of the cgroup limit)", limit, tc.wantLimit)
			}
			if got := debug.SetMemoryLimit(-1); got != tc.wantLimit {
				t.Errorf("runtime memory limit = %d, want %d", got, tc.wantLimit)
			}
		})
	}
}
