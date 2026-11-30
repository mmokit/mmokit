package universe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/logger"
)

// newTraceTestCoord builds a coordinator with the trace verbs registered and
// Config.TraceDir set to dir ("" = recording off).
func newTraceTestCoord(t *testing.T, dir string) (*Process, cmdsys.Command) {
	t.Helper()
	coord := newTestCoordWithCell(t, "0_0", "host-a")
	coord.Log = logger.New()
	coord.cfg.TraceDir = dir
	reg := cmdsys.NewRegistry()
	coord.dispatcher = newTestDispatcher(t, reg, coord)
	if err := registerTraceBuiltins(reg, coord); err != nil {
		t.Fatalf("register: %v", err)
	}
	cmd, ok := reg.Lookup("debug.traces")
	if !ok {
		t.Fatal("debug.traces not registered")
	}
	return coord, cmd
}

func invokeDebugTraces(t *testing.T, cmd cmdsys.Command, args debugTracesArgs) debugTracesResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res, err := cmd.Handler(ctx, &cmdsys.Env{Caller: cmdsys.NewOperatorIdentity("test-op")}, args)
	if err != nil {
		t.Fatalf("debug traces: %v", err)
	}
	return res.(debugTracesResult)
}

// TestDebugTraces_ListsDumpsNewestFirst: the verb lists only flight-recorder
// dumps (not temporary files or strangers), newest first, with the cell and
// tick parsed from the name and the host that wrote them, cut by --limit.
func TestDebugTraces_ListsDumpsNewestFirst(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	write := func(name string, age time.Duration) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("go 1.26 trace\x00\x00\x00"), 0o640); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	write(engine.TraceFileName("cell_0_0", 10, base.Add(-3*time.Minute)), 3*time.Minute)
	write(engine.TraceFileName("cell_0_1", 20, base.Add(-time.Minute)), time.Minute)
	write(engine.TraceFileName("cell_0_0", 30, base.Add(-2*time.Minute)), 2*time.Minute)
	write(".tick-cell_0_0-40-20261130T120000.000Z.trace.tmp", 0) // in flight
	write("notes.txt", 0)

	_, cmd := newTraceTestCoord(t, dir)
	res := invokeDebugTraces(t, cmd, debugTracesArgs{})
	if res.Notice != "" {
		t.Errorf("Notice = %q, want none", res.Notice)
	}
	var got []uint32
	for _, f := range res.Files {
		got = append(got, f.Tick)
		if f.Host == "" || f.Size == 0 || f.Modified == "" {
			t.Errorf("row %+v: missing host, size or time", f)
		}
	}
	if len(got) != 3 || got[0] != 20 || got[1] != 30 || got[2] != 10 {
		t.Fatalf("ticks %v, want [20 30 10] (newest first, dumps only)", got)
	}
	if res.Files[0].Cell != "cell_0_1" {
		t.Errorf("newest row cell %q, want cell_0_1", res.Files[0].Cell)
	}

	res = invokeDebugTraces(t, cmd, debugTracesArgs{Limit: 2})
	if len(res.Files) != 2 || res.Files[0].Tick != 20 {
		t.Fatalf("--limit=2 rows %+v, want the 2 newest", res.Files)
	}
	if !strings.Contains(res.Notice, "showing 2 of 3") {
		t.Errorf("--limit Notice = %q, want it to say 2 of 3", res.Notice)
	}
}

// TestDebugTraces_OffSaysHowToTurnItOn: with no --trace-dir the verb answers
// with an empty table and a notice naming the flag, not an error.
func TestDebugTraces_OffSaysHowToTurnItOn(t *testing.T) {
	_, cmd := newTraceTestCoord(t, "")
	res := invokeDebugTraces(t, cmd, debugTracesArgs{})
	if len(res.Files) != 0 {
		t.Errorf("rows %+v with recording off", res.Files)
	}
	if !strings.Contains(res.Notice, "trace recording is off") || !strings.Contains(res.Notice, "--trace-dir") {
		t.Errorf("Notice = %q, want it to say recording is off and name --trace-dir", res.Notice)
	}
}

// TestMergeTraceListings_NamesOffAndSilentHosts: across hosts, the notice
// names the hosts recording nothing and those that did not answer, while the
// table still carries the hosts that did.
func TestMergeTraceListings_NamesOffAndSilentHosts(t *testing.T) {
	res := mergeTraceListings([]cmdsys.TargetResult{
		{TargetID: "host-a", OK: true, Result: debugTracesFilesResult{Enabled: true, Files: []TraceFileRow{
			{Name: "a", Tick: 1, Modified: "2026-11-30T12:00:00Z"},
		}}},
		{TargetID: "host-b", OK: true, Result: debugTracesFilesResult{}},
		{TargetID: "host-c", OK: false, Error: "timeout"},
	}, 0)
	if len(res.Files) != 1 || res.Files[0].Host != "host-a" {
		t.Fatalf("rows %+v, want host-a's one file", res.Files)
	}
	for _, want := range []string{"off on host-b", "no answer from host-c (timeout)"} {
		if !strings.Contains(res.Notice, want) {
			t.Errorf("Notice = %q, want it to contain %q", res.Notice, want)
		}
	}
}

// TestStartTraceRecorder_FromTraceDir: Start's recorder comes from
// Config.TraceDir, is created once, and leaves the process running without
// one when the directory cannot be made.
func TestStartTraceRecorder_FromTraceDir(t *testing.T) {
	coord := newTestCoordWithCell(t, "0_0", "host-a")
	coord.Log = logger.New()

	// Unusable directory: a regular file stands where the directory goes.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	coord.cfg.TraceDir = filepath.Join(blocker, "traces")
	coord.startTraceRecorder()
	if coord.traces.Load() != nil {
		t.Fatal("recorder started on an unusable directory")
	}

	coord.cfg.TraceDir = filepath.Join(t.TempDir(), "traces")
	coord.startTraceRecorder()
	rec := coord.traces.Load()
	if rec == nil {
		t.Fatal("no recorder with TraceDir set")
	}
	t.Cleanup(rec.Close)
	if rec.Dir() != coord.cfg.TraceDir {
		t.Errorf("recorder dir %q, want %q", rec.Dir(), coord.cfg.TraceDir)
	}
	if _, err := os.Stat(coord.cfg.TraceDir); err != nil {
		t.Errorf("trace dir not created: %v", err)
	}
	coord.startTraceRecorder()
	if coord.traces.Load() != rec {
		t.Error("a second start replaced the process's recorder")
	}
}
