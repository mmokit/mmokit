package engine

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mmokit/mmokit/pkg/logger"
)

// The flight recorder on over-budget ticks (MOD-0.30; endstate §4.7). With a
// trace directory configured, the process keeps the Go runtime's execution
// trace in a moving in-memory window (runtime/trace.FlightRecorder), and a
// cell loop whose tick runs past its period has that window written to disk:
// the scheduler, GC and goroutine history of the seconds that led up to the
// slow tick, readable with `go tool trace`.
//
// The recorder is process-wide because the runtime allows only one flight
// recorder per process; ticks are per cell, so every cell loop of the process
// shares one TraceRecorder (Engine.SetTraceRecorder). It runs alongside
// runtime/trace.Start, so the admin profiler's trace endpoint keeps working.
//
// The cell loop never writes. On an overrun it makes one rate-limit check and,
// at most once per TraceDumpInterval per process, hands a request to the
// recorder's writer goroutine through a one-slot channel without blocking.
// Neither step allocates, so an over-budget tick costs the loop no more than a
// compare-and-swap.

// TraceDumpInterval is the least time between two trace dumps of one process.
// A cell that overruns every tick would otherwise write a multi-megabyte file
// per tick; one window a minute is enough to see why ticks are slow.
const TraceDumpInterval = time.Minute

// Flight-recorder window. MinAge keeps at least the last few seconds, which
// covers the slow tick at any supported tick rate and the GC cycle or
// scheduling stall that usually explains it; MaxBytes bounds the window's
// memory on a busy process, and takes precedence over MinAge.
const (
	traceWindowMinAge   = 5 * time.Second
	traceWindowMaxBytes = 16 << 20
)

// Trace file layout: tick-<cell>-<tick>-<timestamp>.trace, timestamp in UTC.
// Neither the sanitized cell ID nor the timestamp contains '-', the field
// separator, so a name always parses back.
const (
	traceFilePrefix = "tick-"
	traceFileSuffix = ".trace"
	traceTimeLayout = "20060102T150405.000Z"
)

// flightSource is the part of *trace.FlightRecorder the recorder uses; tests
// substitute one that does not start the runtime tracer.
type flightSource interface {
	Start() error
	Stop()
	WriteTo(w io.Writer) (int64, error)
}

// traceRequest is one accepted overrun, handed from a cell loop to the writer.
// A value type with no pointers the loop allocates, so the send is free.
type traceRequest struct {
	cell   string
	tick   uint32
	at     time.Time
	took   time.Duration
	budget time.Duration
}

// TraceRecorder owns the process's flight recorder and the goroutine that
// writes its snapshots. Create one with NewTraceRecorder, give it to every
// engine of the process, and Close it at process shutdown.
type TraceRecorder struct {
	dir      string
	log      *logger.Logger
	src      flightSource
	interval time.Duration

	// last is the UnixNano time of the last accepted dump; 0 means none yet.
	// Compare-and-swapped by the cell loops, so two cells overrunning at once
	// accept one dump between them.
	last atomic.Int64
	reqs chan traceRequest

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// NewTraceRecorder creates dir (0750) if needed, starts the process's flight
// recorder and its writer goroutine. It fails when dir is empty or cannot be
// created, or when another flight recorder is already active in the process.
func NewTraceRecorder(dir string, l *logger.Logger) (*TraceRecorder, error) {
	fr := trace.NewFlightRecorder(trace.FlightRecorderConfig{
		MinAge:   traceWindowMinAge,
		MaxBytes: traceWindowMaxBytes,
	})
	return newTraceRecorder(dir, l, fr)
}

func newTraceRecorder(dir string, l *logger.Logger, src flightSource) (*TraceRecorder, error) {
	if dir == "" {
		return nil, errors.New("engine: trace recorder needs a directory")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("engine: trace directory: %w", err)
	}
	if err := src.Start(); err != nil {
		return nil, fmt.Errorf("engine: start flight recorder: %w", err)
	}
	r := &TraceRecorder{
		dir:      dir,
		log:      l,
		src:      src,
		interval: TraceDumpInterval,
		reqs:     make(chan traceRequest, 1),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go r.run()
	r.logf("flight recorder on: over-budget ticks dump the last %v of execution trace (at most %d MiB) to %s, at most once per %v",
		traceWindowMinAge, traceWindowMaxBytes>>20, dir, r.interval)
	return r, nil
}

// Dir is the directory the recorder writes to.
func (r *TraceRecorder) Dir() string { return r.dir }

// Close stops the writer goroutine, after it writes a dump already accepted,
// and stops the flight recorder. Safe to call more than once; overruns
// reported after Close are dropped.
func (r *TraceRecorder) Close() {
	r.closeOnce.Do(func() {
		close(r.stop)
		<-r.done
		r.src.Stop()
		r.logf("flight recorder stopped")
	})
}

// overBudget reports one tick that ran past its period. It runs on a cell
// loop: it never blocks and never allocates. It returns whether a dump was
// accepted — false when one was accepted less than the dump interval before
// at, or when the writer still holds an earlier request.
func (r *TraceRecorder) overBudget(cell string, tick uint32, at time.Time, took, budget time.Duration) bool {
	now := at.UnixNano()
	last := r.last.Load()
	if last != 0 && now-last < int64(r.interval) {
		return false
	}
	if !r.last.CompareAndSwap(last, now) {
		return false // another cell took this window's dump
	}
	select {
	case r.reqs <- traceRequest{cell: cell, tick: tick, at: at, took: took, budget: budget}:
		return true
	default:
		return false
	}
}

// run is the writer goroutine. On stop it still writes a request that was
// accepted before Close, so an overrun just before shutdown is not lost.
func (r *TraceRecorder) run() {
	defer close(r.done)
	for {
		select {
		case req := <-r.reqs:
			r.write(req)
		case <-r.stop:
			select {
			case req := <-r.reqs:
				r.write(req)
			default:
			}
			return
		}
	}
}

// write snapshots the flight recorder into the request's file. It writes a
// hidden temporary file and renames it, so a listing never shows a partial
// trace. A failure is logged and the file removed; it never stops the process.
func (r *TraceRecorder) write(req traceRequest) {
	name := TraceFileName(req.cell, req.tick, req.at)
	final := filepath.Join(r.dir, name)
	tmp := filepath.Join(r.dir, "."+name+".tmp")
	n, err := r.writeFile(tmp)
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err != nil {
		_ = os.Remove(tmp)
		r.logf("flight recorder: tick %d of cell %s took %v (period %v); trace not written: %v",
			req.tick, req.cell, req.took, req.budget, err)
		return
	}
	r.logf("flight recorder: tick %d of cell %s took %v (period %v); wrote %s (%d bytes)",
		req.tick, req.cell, req.took, req.budget, final, n)
}

func (r *TraceRecorder) writeFile(path string) (int64, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return 0, err
	}
	w := bufio.NewWriterSize(f, 64<<10)
	n, err := r.src.WriteTo(w)
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// logf writes under engine:loop, falling back to the standard logger when the
// category is off: a dump is rare (once a minute at most) and the operator
// needs to know a trace exists.
func (r *TraceRecorder) logf(format string, args ...any) {
	const cat = "engine:loop"
	if r.log != nil && r.log.IsEnabled(cat) {
		r.log.Log(cat, format, args...)
		return
	}
	log.Printf("[%s] %s", cat, fmt.Sprintf(format, args...))
}

// TraceFileName is the file a dump of cell's tick at time at is written to:
// tick-<cell>-<tick>-<UTC timestamp>.trace. Characters of cell other than
// ASCII letters, digits, '_' and '.' become '_'; an empty cell is "unknown".
func TraceFileName(cell string, tick uint32, at time.Time) string {
	return traceFilePrefix + sanitizeTraceCell(cell) + "-" + strconv.FormatUint(uint64(tick), 10) +
		"-" + at.UTC().Format(traceTimeLayout) + traceFileSuffix
}

func sanitizeTraceCell(cell string) string {
	if cell == "" {
		return "unknown"
	}
	return strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '.':
			return c
		}
		return '_'
	}, cell)
}

// TraceFile is one dump in a trace directory.
type TraceFile struct {
	Name     string
	Cell     string // sanitized, as in the file name
	Tick     uint32
	Size     int64
	Modified time.Time
}

// parseTraceFileName splits a dump's name into its cell and tick.
func parseTraceFileName(name string) (cell string, tick uint32, ok bool) {
	rest, ok := strings.CutPrefix(name, traceFilePrefix)
	if !ok {
		return "", 0, false
	}
	if rest, ok = strings.CutSuffix(rest, traceFileSuffix); !ok {
		return "", 0, false
	}
	i := strings.LastIndexByte(rest, '-')
	if i < 0 {
		return "", 0, false
	}
	if _, err := time.Parse(traceTimeLayout, rest[i+1:]); err != nil {
		return "", 0, false
	}
	rest = rest[:i]
	j := strings.LastIndexByte(rest, '-')
	if j <= 0 {
		return "", 0, false
	}
	t, err := strconv.ParseUint(rest[j+1:], 10, 32)
	if err != nil {
		return "", 0, false
	}
	return rest[:j], uint32(t), true
}

// ListTraceFiles returns the dumps in dir, newest first. Files that are not
// dumps (other names, temporary files, directories) are skipped. A directory
// that does not exist yet holds no dumps.
func ListTraceFiles(dir string) ([]TraceFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []TraceFile
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		cell, tick, ok := parseTraceFileName(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // removed since ReadDir
		}
		out = append(out, TraceFile{
			Name: e.Name(), Cell: cell, Tick: tick, Size: info.Size(), Modified: info.ModTime(),
		})
	}
	slices.SortFunc(out, func(a, b TraceFile) int {
		if c := b.Modified.Compare(a.Modified); c != 0 {
			return c
		}
		return strings.Compare(b.Name, a.Name)
	})
	return out, nil
}
