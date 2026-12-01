package universe

import (
	"fmt"
	"strings"
	"testing"
)

// TestBuildRefusesAHostWithoutItsControlStream is MOD-2.7's step-4 test. A
// host takes its cells from the coordinator and acks their release over
// MeshControl (MOD-2.5c), so a host role without the coordinator role in its
// process must run alone and dial one: Build refuses host,gateway and
// host,service without coordinator, and a lone host without
// --coordinator-addr, before it binds or dials anything.
func TestBuildRefusesAHostWithoutItsControlStream(t *testing.T) {
	cases := []struct {
		mode, addr, want string
	}{
		{"host,gateway", "127.0.0.1:1", "a host and a gateway share a process only beside the coordinator role"},
		{"gateway,host", "127.0.0.1:1", "a host and a gateway share a process only beside the coordinator role"},
		{"host,service", "127.0.0.1:1", "a host without the coordinator role runs alone"},
		{"host", "", "--mode=host alone requires --coordinator-addr"},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			got := buildPanic(Config{Mode: tc.mode, CoordinatorAddr: tc.addr, Headless: true, CellsX: 1, CellsY: 1})
			if !strings.Contains(got, tc.want) {
				t.Fatalf("Build(--mode=%s) panicked with %q; want a refusal containing %q", tc.mode, got, tc.want)
			}
		})
	}

	// The role sets a host is allowed in beside the coordinator still build.
	// (A lone host dialing one is every distributed fixture's host.)
	for _, cfg := range []Config{
		{Mode: "coordinator,host,gateway", Headless: true, CellsX: 1, CellsY: 1},
		{Mode: "coordinator,host", Headless: true, CellsX: 1, CellsY: 1},
	} {
		if got := buildPanic(cfg); got != "" {
			t.Errorf("Build(--mode=%s) panicked: %s", cfg.Mode, got)
		}
	}
}

// buildPanic builds a process from cfg, shuts it down, and returns what Build
// panicked with, or "" when it did not.
func buildPanic(cfg Config) (msg string) {
	c := New(cfg)
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
			return
		}
		c.Shutdown()
	}()
	c.Build()
	return ""
}
