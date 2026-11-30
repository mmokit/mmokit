package engine

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/metrics"
)

// TestOverBudgetTickDumpsTrace is MOD-0.30's exit test. A manual clock makes
// chosen ticks run past their period; each overrun asks the process's flight
// recorder for a dump, and the recorder writes at most one per minute. The
// recorder is the real runtime/trace.FlightRecorder, so the files are real
// execution traces.
func TestOverBudgetTickDumpsTrace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traces") // absent: the recorder creates it
	rec, err := NewTraceRecorder(dir, nil)
	if err != nil {
		t.Fatalf("NewTraceRecorder: %v", err)
	}
	t.Cleanup(rec.Close)

	const cell = "cell_3_4"
	eng := newLoopTestEngine()
	eng.Metrics = metrics.NewCellMetrics(cell, 50*time.Millisecond,
		func() metrics.TickStats { return metrics.TickStats{} },
		func() (uint64, uint64, int) { return 0, 0, 0 })
	eng.SetTraceRecorder(rec)

	clock := newManualClock()
	var overrun time.Duration // how far past the period the next tick runs
	var gl *GameLoop
	slow := updateFunc(func(float32) {
		if overrun > 0 {
			clock.advance(gl.sched.Period + overrun)
		}
	})
	gl = NewGameLoop(eng, []System{slow}, []string{"slow"}, Hooks{})
	gl.now = clock.now
	tick := func(over time.Duration) {
		t.Helper()
		overrun = over
		if f := gl.tick(gl.sched.Dt); f != nil {
			t.Fatalf("tick faulted: %s", f)
		}
	}

	// Tick 1 is on budget: no dump. Tick 2 overruns: one dump.
	tick(0)
	tick(time.Millisecond)
	files := waitTraceFiles(t, dir, 1)
	assertTraceFile(t, dir, files[0], cell, 2)

	// Tick 3 overruns within the minute: rate-limited, no second file.
	tick(time.Millisecond)
	// Tick 4, a minute later, overruns again: the second dump.
	clock.advance(TraceDumpInterval)
	tick(time.Millisecond)
	files = waitTraceFiles(t, dir, 2)
	var ticks []uint32
	for _, f := range files {
		ticks = append(ticks, f.Tick)
	}
	if !(ticks[0] == 4 && ticks[1] == 2) && !(ticks[0] == 2 && ticks[1] == 4) {
		t.Fatalf("dumped ticks %v, want 2 and 4 (tick 3 was inside the minute)", ticks)
	}
	for _, f := range files {
		if f.Tick == 4 {
			assertTraceFile(t, dir, f, cell, 4)
		}
	}

	// Nothing else appears once the writer is stopped.
	rec.Close()
	if got, _ := ListTraceFiles(dir); len(got) != 2 {
		t.Fatalf("%d trace files after Close, want 2", len(got))
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&^0o750 != 0 {
		t.Errorf("trace dir mode %v, want at most 0750", perm)
	}
}

// waitTraceFiles polls dir until it holds want dumps. The writer renames a
// finished file into place, so a listed file is complete.
func waitTraceFiles(t *testing.T, dir string, want int) []TraceFile {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		files, err := ListTraceFiles(dir)
		if err != nil {
			t.Fatalf("ListTraceFiles: %v", err)
		}
		if len(files) == want {
			return files
		}
		if len(files) > want || time.Now().After(deadline) {
			t.Fatalf("trace dir holds %d dumps, want %d", len(files), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// assertTraceFile checks a dump's name, mode and contents: the cell and tick
// are in the name, the file is at most 0640, and it holds a Go execution
// trace (the runtime's "go 1.N trace" header).
func assertTraceFile(t *testing.T, dir string, f TraceFile, cell string, tick uint32) {
	t.Helper()
	if f.Cell != cell || f.Tick != tick {
		t.Errorf("dump %s parsed as cell %q tick %d, want %q tick %d", f.Name, f.Cell, f.Tick, cell, tick)
	}
	if !strings.HasPrefix(f.Name, "tick-"+cell+"-") || !strings.HasSuffix(f.Name, ".trace") {
		t.Errorf("dump name %q, want tick-%s-%d-<time>.trace", f.Name, cell, tick)
	}
	path := filepath.Join(dir, f.Name)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&^0o640 != 0 {
		t.Errorf("dump mode %v, want at most 0640", perm)
	}
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	head := make([]byte, 16)
	if _, err := io.ReadFull(fh, head); err != nil {
		t.Fatalf("dump %s: %v", f.Name, err)
	}
	if !bytes.HasPrefix(head, []byte("go 1.")) || !bytes.Contains(head, []byte(" trace")) {
		t.Errorf("dump %s starts %q, want a Go execution trace header", f.Name, head)
	}
	if f.Size <= int64(len(head)) {
		t.Errorf("dump %s is %d bytes: header only", f.Name, f.Size)
	}
}

// TestTraceFileName_SanitizesAndParses pins the file-name contract the
// `debug traces` verb reads back: cell IDs keep their safe characters, and
// path separators, spaces and the '-' field separator become '_', so a name
// always parses back to its cell and tick.
func TestTraceFileName_SanitizesAndParses(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 34, 56, 789_000_000, time.UTC)
	cases := []struct {
		cell, wantCell string
	}{
		{"cell_0_0", "cell_0_0"},
		{"../a/b c", ".._a_b_c"},
		{"x-y-z", "x_y_z"},
		{"", "unknown"},
	}
	for _, c := range cases {
		name := TraceFileName(c.cell, 1234, at)
		if strings.ContainsAny(name, "/\\ ") {
			t.Errorf("TraceFileName(%q) = %q: unsafe character", c.cell, name)
		}
		want := "tick-" + c.wantCell + "-1234-20261130T123456.789Z.trace"
		if name != want {
			t.Errorf("TraceFileName(%q) = %q, want %q", c.cell, name, want)
		}
		cell, tick, ok := parseTraceFileName(name)
		if !ok || cell != c.wantCell || tick != 1234 {
			t.Errorf("parse %q = %q, %d, %t", name, cell, tick, ok)
		}
	}
	for _, bad := range []string{"tick-c-1-x.trace", "tick-c-x-20261130T123456.789Z.trace", ".tick-c-1-20261130T123456.789Z.trace.tmp", "notes.txt"} {
		if _, _, ok := parseTraceFileName(bad); ok {
			t.Errorf("parseTraceFileName(%q) ok, want rejected", bad)
		}
	}
}
