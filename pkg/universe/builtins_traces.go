package universe

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/engine"
)

// The flight recorder's process side (MOD-0.30): Start creates the one
// recorder of the process from --trace-dir and hands it to every cell engine,
// Shutdown closes it, and `debug traces` lists what it wrote.
//
// The files stay on the disk of the host that wrote them; `debug traces`
// says which host, and the operator copies them from there (scp, a volume
// mount) and opens them with `go tool trace <file>`. They are not served over
// HTTP: the admin listener runs on the coordinator, which in a distributed
// cluster runs no cells and so writes no traces.

// startTraceRecorder starts the flight recorder when Config.TraceDir is set,
// and installs it on every cell created so far; createNode installs it on
// later ones. A recorder that cannot start (unwritable directory, another
// flight recorder already active in this OS process) is logged and the
// process runs without one: tracing is a diagnostic, not a reason to refuse
// to serve.
func (c *Process) startTraceRecorder() {
	dir := c.cfg.TraceDir
	if dir == "" || c.traces.Load() != nil {
		return
	}
	rec, err := engine.NewTraceRecorder(dir, c.Log)
	if err != nil {
		c.Log.Log(CatEngineLoop, "flight recorder off: %v", err)
		return
	}
	c.traces.Store(rec)
	cells := c.CellsSnapshot()
	for _, cell := range cells {
		if cell.Engine != nil {
			cell.Engine.SetTraceRecorder(rec)
		}
	}
	c.Log.Log(CatEngineLoop, "flight recorder installed on %d cell(s)", len(cells))
}

// traceCapability gates both trace verbs. A trace holds every goroutine's
// stacks, like the profiler behind admin.debug, so listing is an operator
// verb, not a player one.
const traceCapability cmdsys.Capability = "debug.traces"

// defaultTraceLimit is how many dumps `debug traces` lists without --limit.
const defaultTraceLimit = 20

type debugTracesArgs struct {
	Limit int `cmd:"optional,name=limit,help=list at most N files, newest first (default 20)"`
}

// TraceFileRow is one dump in the `debug traces` table.
type TraceFileRow struct {
	Host     string
	Name     string
	Cell     string
	Tick     uint32
	Size     int64
	Modified string
}

type debugTracesResult struct {
	Files []TraceFileRow `cmd:"table"`
	// Notice says why the table is short: no host records traces, some do
	// not, or a host did not answer. Empty when every host listed its files.
	Notice string
}

// debugTracesFilesArgs is the per-host worker's input (no arguments).
type debugTracesFilesArgs struct{}

// debugTracesFilesResult is one process's dumps. Enabled is false when the
// process runs without --trace-dir; Dir is the directory it lists.
type debugTracesFilesResult struct {
	Enabled bool
	Dir     string
	Files   []TraceFileRow `cmd:"table"`
}

// registerTraceBuiltins registers `debug traces` and its per-host worker
// debug.traces.files. The trace directory is per process and the cells that
// write to it are on hosts, so the worker fans out to every host
// (RouteAllHosts) the way perf.snapshot does; on a single process the route
// falls back to the local one.
func registerTraceBuiltins(reg *cmdsys.Registry, coord *Process) error {
	if err := reg.Register(cmdsys.Command{
		Verb:        "debug.traces.files",
		Capability:  traceCapability,
		Description: "this host's flight-recorder dumps (internal; fans out via `debug traces`)",
		Route:       cmdsys.RouteAllHosts,
		Args:        debugTracesFilesArgs{},
		Result:      debugTracesFilesResult{},
		Hidden:      true,
		Handler: func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
			return coord.localTraceFiles()
		},
	}); err != nil {
		return fmt.Errorf("debug.traces.files: %w", err)
	}

	if err := reg.Register(cmdsys.Command{
		Verb:        "debug.traces",
		Capability:  traceCapability,
		Description: "list flight-recorder trace dumps of over-budget ticks on every host, newest first",
		Usage:       "debug traces [--limit=<n>]",
		Examples:    []string{"debug traces", "debug traces --limit=5"},
		Route:       cmdsys.RouteLocal,
		Args:        debugTracesArgs{},
		Result:      debugTracesResult{},
		Handler: func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
			args := raw.(debugTracesArgs)
			if args.Limit < 0 {
				return nil, fmt.Errorf("--limit must not be negative, got %d", args.Limit)
			}
			inner, err := coord.dispatcher.InvokeInternal(ctx, env, "debug.traces.files", debugTracesFilesArgs{})
			if err != nil {
				return nil, fmt.Errorf("debug traces: %w", err)
			}
			res := mergeTraceListings(inner.PerTarget, args.Limit)
			coord.Log.Log(CatEngineLoop, "debug traces: %d file(s) listed from %d host(s)",
				len(res.Files), len(inner.PerTarget))
			return res, nil
		},
	}); err != nil {
		return fmt.Errorf("debug.traces: %w", err)
	}
	return nil
}

// localTraceFiles lists this process's trace directory. It reads
// Config.TraceDir rather than the recorder, so dumps from an earlier run stay
// listable even when this run's recorder could not start.
func (c *Process) localTraceFiles() (debugTracesFilesResult, error) {
	dir := c.cfg.TraceDir
	if dir == "" {
		return debugTracesFilesResult{}, nil
	}
	files, err := engine.ListTraceFiles(dir)
	if err != nil {
		return debugTracesFilesResult{}, fmt.Errorf("list %s: %w", dir, err)
	}
	rows := make([]TraceFileRow, 0, len(files))
	for _, f := range files {
		rows = append(rows, TraceFileRow{
			Name:     f.Name,
			Cell:     f.Cell,
			Tick:     f.Tick,
			Size:     f.Size,
			Modified: f.Modified.UTC().Format(time.RFC3339),
		})
	}
	return debugTracesFilesResult{Enabled: true, Dir: dir, Files: rows}, nil
}

// mergeTraceListings joins the hosts' listings into one table, newest first,
// cut to limit (0 = defaultTraceLimit), and explains in Notice what is
// missing from it.
func mergeTraceListings(targets []cmdsys.TargetResult, limit int) debugTracesResult {
	if limit == 0 {
		limit = defaultTraceLimit
	}
	var rows []TraceFileRow
	var off, failed []string
	enabled := 0
	for _, tr := range targets {
		if !tr.OK {
			failed = append(failed, fmt.Sprintf("%s (%s)", tr.TargetID, tr.Error))
			continue
		}
		r, ok := tr.Result.(debugTracesFilesResult)
		if !ok {
			failed = append(failed, fmt.Sprintf("%s (unexpected result %T)", tr.TargetID, tr.Result))
			continue
		}
		if !r.Enabled {
			off = append(off, tr.TargetID)
			continue
		}
		enabled++
		for _, f := range r.Files {
			f.Host = tr.TargetID
			rows = append(rows, f)
		}
	}
	// RFC 3339 in UTC sorts chronologically as text.
	slices.SortStableFunc(rows, func(a, b TraceFileRow) int {
		if c := cmp.Compare(b.Modified, a.Modified); c != 0 {
			return c
		}
		return cmp.Compare(b.Name, a.Name)
	})
	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}

	var notes []string
	switch {
	case enabled == 0 && len(failed) == 0:
		notes = append(notes, "trace recording is off: start a host with --trace-dir=<dir> to dump a flight-recorder trace when a tick runs over its period")
	case len(off) > 0:
		notes = append(notes, "trace recording is off on "+strings.Join(off, ", "))
	}
	if len(failed) > 0 {
		notes = append(notes, "no answer from "+strings.Join(failed, ", "))
	}
	if total > len(rows) {
		notes = append(notes, fmt.Sprintf("showing %d of %d files (--limit)", len(rows), total))
	}
	return debugTracesResult{Files: rows, Notice: strings.Join(notes, "; ")}
}
