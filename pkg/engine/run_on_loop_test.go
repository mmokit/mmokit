package engine

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// waitForQueued blocks until n jobs are sitting in the loop queue. The send
// into the buffered queue has no receiver, so there is no handshake to wait
// on; the condition is exact and the deadline only bounds a failure.
func waitForQueued(t *testing.T, eng *Engine, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(eng.loopQ.ch) != n {
		if time.Now().After(deadline) {
			t.Fatalf("queue holds %d jobs, want %d", len(eng.loopQ.ch), n)
		}
		runtime.Gosched()
	}
}

// TestRunOnLoop_AbandonedJobNeverExecutes is the direct regression for
// CE-008's third defect. A caller whose context expires while its job is
// queued used to return to its own error handling while the closure stayed in
// the queue and ran on a later tick — applying a mutation on behalf of a
// request that had already given up. Admin verbs derive their context from the
// HTTP request, so closing a browser tab was enough to trigger it.
func TestRunOnLoop_AbandonedJobNeverExecutes(t *testing.T) {
	eng := newLoopTestEngine()
	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()

	var ran atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(ctx, func() error {
			ran.Add(1)
			return nil
		})
	}()
	waitForQueued(t, eng, 1)

	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnLoop returned %v, want context.Canceled", err)
	}

	// Two ticks: the first drains the abandoned job, the second proves it was
	// discarded rather than deferred.
	h.tick()
	h.tick()
	h.stop()

	if got := ran.Load(); got != 0 {
		t.Fatalf("abandoned job executed %d times, want 0", got)
	}
	if n := len(eng.loopQ.ch); n != 0 {
		t.Fatalf("queue still holds %d jobs, want 0", n)
	}
}

// TestRunOnLoop_LoopDeliversResult is the counterpart: a job the loop claims
// runs exactly once and its error reaches the caller.
func TestRunOnLoop_LoopDeliversResult(t *testing.T) {
	eng := newLoopTestEngine()
	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()

	want := errors.New("job failed")
	var ran atomic.Int32
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(context.Background(), func() error {
			ran.Add(1)
			return want
		})
	}()
	waitForQueued(t, eng, 1)

	h.tick()
	if err := <-errCh; !errors.Is(err, want) {
		t.Fatalf("RunOnLoop returned %v, want %v", err, want)
	}
	h.stop()

	if got := ran.Load(); got != 1 {
		t.Fatalf("job ran %d times, want 1", got)
	}
}

// TestRunOnLoop_ClaimedJobOutlivesItsCaller pins the deliberate consequence of
// the claim: once the loop owns a job, a caller whose context expires still
// waits for it. Returning early is what allowed a cancelled cross-cell
// transfer to tear its cell down while an adopted-user closure was still
// writing to it, so the deadline is soft by at most one job's runtime.
func TestRunOnLoop_ClaimedJobOutlivesItsCaller(t *testing.T) {
	eng := newLoopTestEngine()
	gl := NewGameLoop(eng, nil, nil, Hooks{})

	started := make(chan struct{})
	release := make(chan struct{})
	var ran atomic.Bool

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(ctx, func() error {
			close(started)
			<-release
			ran.Store(true)
			return nil
		})
	}()
	waitForQueued(t, eng, 1)

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		gl.processAdminCmds()
	}()
	<-started // the drain owns the job and is inside fn

	// The caller now gives up. Its job is already claimed, so it must wait.
	cancel()
	select {
	case err := <-errCh:
		t.Fatalf("caller returned %v while its claimed job was still running", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("caller returned %v, want the job's nil result", err)
	}
	<-drained
	if !ran.Load() {
		t.Fatal("claimed job did not run")
	}
}

// TestLoopJobClaim_ExactlyOnce pins the primitive itself under contention.
func TestLoopJobClaim_ExactlyOnce(t *testing.T) {
	job := &loopJob{done: make(chan struct{})}
	if !job.claim() {
		t.Fatal("first claim failed")
	}
	if job.claim() {
		t.Fatal("second claim succeeded; the job would run twice")
	}

	const racers = 32
	for round := 0; round < 100; round++ {
		j := &loopJob{done: make(chan struct{})}
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < racers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if j.claim() {
					wins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if got := wins.Load(); got != 1 {
			t.Fatalf("round %d: %d goroutines claimed the job, want exactly 1", round, got)
		}
	}
}

// TestSubmitLoopJob_NeverAbandoned records that fire-and-forget jobs have no
// caller to abandon them, so the claim never blocks their execution.
func TestSubmitLoopJob_NeverAbandoned(t *testing.T) {
	eng := newLoopTestEngine()
	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()

	var ran atomic.Int32
	if err := eng.SubmitLoopJob(func() error { ran.Add(1); return nil }, nil); err != nil {
		t.Fatalf("SubmitLoopJob returned %v, want nil", err)
	}
	waitForQueued(t, eng, 1)
	h.tick()
	h.stop()

	if got := ran.Load(); got != 1 {
		t.Fatalf("submitted job ran %d times, want 1", got)
	}
}

// TestRunOnLoop_StoppedLoopReturnsErrCellStopped uses context.Background()
// deliberately. The tune.* verbs in internal/tunectl add no deadline of
// their own, so before the gate existed their jobs queued into a channel
// nobody would ever drain and the caller blocked forever. With no deadline here, a regression hangs to the go test
// timeout instead of passing quietly.
func TestRunOnLoop_StoppedLoopReturnsErrCellStopped(t *testing.T) {
	eng := newLoopTestEngine()
	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()
	h.tick()
	h.stop()

	var ran atomic.Int32
	err := eng.RunOnLoop(context.Background(), func() error {
		ran.Add(1)
		return nil
	})
	if !errors.Is(err, ErrCellStopped) {
		t.Fatalf("RunOnLoop returned %v, want ErrCellStopped", err)
	}
	if got := ran.Load(); got != 0 {
		t.Fatalf("job ran %d times on a stopped loop, want 0", got)
	}

	if err := eng.SubmitLoopJob(func() error { ran.Add(1); return nil }, nil); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("SubmitLoopJob returned %v, want ErrCellStopped", err)
	}
	if got := ran.Load(); got != 0 {
		t.Fatalf("job ran %d times on a stopped loop, want 0", got)
	}
}

// TestRunOnLoop_NeverStartedStillQueues pins the other half of the
// distinction. Cells schedule work into the window between construction and
// the first tick on purpose — cell_transfer_executor's populate closure and
// partition's rewire directives both do — so "no loop running" must not mean
// "will never run". A caller here waits for its context, not ErrCellStopped.
func TestRunOnLoop_NeverStartedStillQueues(t *testing.T) {
	eng := newLoopTestEngine()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(ctx, func() error { return nil })
	}()
	waitForQueued(t, eng, 1)
	cancel()

	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnLoop on a never-started loop returned %v, want context.Canceled", err)
	}
	if errors.Is(<-func() chan error {
		c := make(chan error, 1)
		c <- eng.SubmitLoopJob(func() error { return nil }, nil)
		return c
	}(), ErrCellStopped) {
		t.Fatal("SubmitLoopJob refused a never-started loop; it must queue")
	}
}

// TestRetireLoop_NeverStartedFailsJobsAndRefusesRun pins Engine.RetireLoop,
// the engine half of Cell.Shutdown's latch (MOD-0.23). A job queued on a loop
// that has not started is waiting for a first tick; once the owner retires the
// loop that tick never comes, so the job fails with ErrCellStopped instead of
// waiting forever, later jobs are refused, and a later Run returns at once
// rather than reopening the queue. LoopStopped tells the states apart where
// HasLoopRunning cannot: false before start, true once retired.
func TestRetireLoop_NeverStartedFailsJobsAndRefusesRun(t *testing.T) {
	eng := newLoopTestEngine()
	if eng.LoopStopped() {
		t.Fatal("LoopStopped is true on a loop that has not started")
	}

	var ran atomic.Int32
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(context.Background(), func() error { ran.Add(1); return nil })
	}()
	waitForQueued(t, eng, 1)

	eng.RetireLoop()
	if err := <-errCh; !errors.Is(err, ErrCellStopped) {
		t.Fatalf("job queued before RetireLoop returned %v, want ErrCellStopped", err)
	}
	if !eng.LoopStopped() {
		t.Fatal("LoopStopped is false after RetireLoop")
	}
	if err := eng.SubmitLoopJob(func() error { ran.Add(1); return nil }, nil); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("SubmitLoopJob after RetireLoop returned %v, want ErrCellStopped", err)
	}

	gl := NewGameLoop(eng, nil, nil, Hooks{})
	returned := make(chan struct{})
	go func() {
		gl.Run(context.Background())
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("Run on a retired loop did not return")
	}
	if !eng.LoopStopped() || eng.HasLoopRunning() {
		t.Fatalf("after Run on a retired loop: LoopStopped=%v HasLoopRunning=%v, want true/false",
			eng.LoopStopped(), eng.HasLoopRunning())
	}
	if n := ran.Load(); n != 0 {
		t.Fatalf("%d job(s) ran on a retired loop, want 0", n)
	}
}

// TestLoopStopped_TracksExitAndRestart pins that LoopStopped follows the
// queue's gate across an ordinary exit and restart: an exited loop refuses
// jobs until a later Run reopens it, unlike a retired one.
func TestLoopStopped_TracksExitAndRestart(t *testing.T) {
	eng := newLoopTestEngine()
	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()
	h.tick()
	if eng.LoopStopped() {
		t.Fatal("LoopStopped is true while the loop runs")
	}
	h.stop()
	if !eng.LoopStopped() {
		t.Fatal("LoopStopped is false after the loop exited")
	}

	h2 := newLoopHarness(t, eng, nil, nil, Hooks{})
	h2.start()
	h2.tick()
	if eng.LoopStopped() {
		t.Fatal("LoopStopped is still true after the loop was restarted")
	}
	h2.stop()
}

// TestLoopQueue_StopFailsQueuedJobs covers the shutdown drain itself, with no
// callers racing it: every job still queued when the loop exits is failed
// with ErrCellStopped, not silently orphaned and not run. Before this,
// ErrCellStopped was declared and returned by nothing.
func TestLoopQueue_StopFailsQueuedJobs(t *testing.T) {
	q := newLoopQueue(8)
	var ran atomic.Int32
	jobs := make([]*loopJob, 3)
	for i := range jobs {
		jobs[i] = &loopJob{fn: func() error { ran.Add(1); return nil }, done: make(chan struct{})}
		q.ch <- jobs[i]
	}

	if n := q.stop(); n != 3 {
		t.Fatalf("stop() failed %d jobs, want 3", n)
	}
	for i, job := range jobs {
		select {
		case <-job.done:
		default:
			t.Fatalf("job %d was left unresolved by the drain", i)
		}
		if !errors.Is(job.err, ErrCellStopped) {
			t.Errorf("job %d err = %v, want ErrCellStopped", i, job.err)
		}
	}
	if got := ran.Load(); got != 0 {
		t.Fatalf("%d queued jobs ran during shutdown, want 0", got)
	}
}

// TestLoopQueue_StopReleasesWaiters is the same shutdown seen from the
// callers' side. It deliberately does not assert stop()'s return: a caller
// whose post-send gate re-check fires first reclaims its own job, so the
// drain's count is a lower bound. What must hold is that every waiter is
// released with ErrCellStopped and no closure runs.
func TestLoopQueue_StopReleasesWaiters(t *testing.T) {
	eng := newLoopTestEngine()

	const waiters = 3
	var ran atomic.Int32
	errs := make(chan error, waiters)
	for i := 0; i < waiters; i++ {
		go func() {
			errs <- eng.RunOnLoop(context.Background(), func() error {
				ran.Add(1)
				return nil
			})
		}()
	}
	waitForQueued(t, eng, waiters)

	eng.loopQ.stop()
	for i := 0; i < waiters; i++ {
		if err := <-errs; !errors.Is(err, ErrCellStopped) {
			t.Fatalf("waiter %d returned %v, want ErrCellStopped", i, err)
		}
	}
	if got := ran.Load(); got != 0 {
		t.Fatalf("%d queued jobs ran during shutdown, want 0", got)
	}
}

// TestLoopQueue_StopSkipsAbandonedJobs — the drain must not resolve a job its
// caller already claimed; doing so would close an already-settled done.
func TestLoopQueue_StopSkipsAbandonedJobs(t *testing.T) {
	eng := newLoopTestEngine()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(ctx, func() error { return nil })
	}()
	waitForQueued(t, eng, 1)
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller returned %v, want context.Canceled", err)
	}

	if n := eng.loopQ.stop(); n != 0 {
		t.Fatalf("stop() failed %d jobs, want 0 — the caller already owned it", n)
	}
}

// TestSubmitLoopJob_ErrorsOnStoppedAndFull pins the reason this returns an
// error rather than a bool. The dangerous old answer was `true` on a dead
// engine: op_dispatch_cell read it as queued and left the client's typed-op
// promise pending forever.
func TestSubmitLoopJob_ErrorsOnStoppedAndFull(t *testing.T) {
	eng := newLoopTestEngine()
	eng.loopQ = newLoopQueue(1)

	if err := eng.SubmitLoopJob(func() error { return nil }, nil); err != nil {
		t.Fatalf("first submit returned %v, want nil", err)
	}
	if err := eng.SubmitLoopJob(func() error { return nil }, nil); !errors.Is(err, ErrLoopQueueFull) {
		t.Fatalf("submit into a full queue returned %v, want ErrLoopQueueFull", err)
	}

	eng.loopQ.stop()
	if err := eng.SubmitLoopJob(func() error { return nil }, nil); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("submit into a stopped queue returned %v, want ErrCellStopped", err)
	}
}

// TestLoopQueue_RestartAfterStop — Cell.Run is re-entered on the same engine,
// so the gate is per-run. A per-engine latch would leave a restarted cell
// permanently refusing jobs.
func TestLoopQueue_RestartAfterStop(t *testing.T) {
	eng := newLoopTestEngine()

	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()
	h.stop()
	if err := eng.RunOnLoop(context.Background(), func() error { return nil }); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("after stop, RunOnLoop returned %v, want ErrCellStopped", err)
	}

	h2 := newLoopHarness(t, eng, nil, nil, Hooks{})
	h2.start()
	var ran atomic.Int32
	errCh := make(chan error, 1)
	go func() {
		errCh <- eng.RunOnLoop(context.Background(), func() error { ran.Add(1); return nil })
	}()
	waitForQueued(t, eng, 1)
	h2.tick()
	if err := <-errCh; err != nil {
		t.Fatalf("after restart, RunOnLoop returned %v, want nil", err)
	}
	h2.stop()
	if got := ran.Load(); got != 1 {
		t.Fatalf("job ran %d times after restart, want 1", got)
	}
}

// TestRunOnLoop_NilQueue — six Engines in this repository are built as struct
// literals and carry no queue. They reach RunOnLoop only through gates today;
// answering ErrCellStopped is cheaper than a nil dereference behind a gate.
func TestRunOnLoop_NilQueue(t *testing.T) {
	eng := &Engine{}
	if err := eng.RunOnLoop(context.Background(), func() error { return nil }); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("RunOnLoop on a queueless engine returned %v, want ErrCellStopped", err)
	}
	if err := eng.SubmitLoopJob(func() error { return nil }, nil); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("SubmitLoopJob on a queueless engine returned %v, want ErrCellStopped", err)
	}
}

// TestLoopQueue_ConcurrentStopRace races callers against the drain with no
// deadline anywhere, so a caller that fails to resolve hangs the test rather
// than reporting a plausible error. Aimed at the -race gate.
func TestLoopQueue_ConcurrentStopRace(t *testing.T) {
	for round := 0; round < 20; round++ {
		eng := newLoopTestEngine()
		var ranAfterStop atomic.Int32
		var stopped atomic.Bool

		const callers = 64
		var wg sync.WaitGroup
		start := make(chan struct{})
		results := make(chan error, callers)
		for i := 0; i < callers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results <- eng.RunOnLoop(context.Background(), func() error {
					if stopped.Load() {
						ranAfterStop.Add(1)
					}
					return nil
				})
			}()
		}
		var stopWG sync.WaitGroup
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			<-start
			eng.loopQ.stop()
			stopped.Store(true)
		}()
		close(start)
		stopWG.Wait()
		// No second stop() and no drain: a caller whose send won the race
		// against the closed gate has to resolve itself, via the post-send
		// re-check or the gate arm of its wait select. If it cannot, this
		// hangs to the test timeout.
		wg.Wait()
		close(results)

		for err := range results {
			if err != nil && !errors.Is(err, ErrCellStopped) {
				t.Fatalf("round %d: caller returned %v, want nil or ErrCellStopped", round, err)
			}
		}
		if got := ranAfterStop.Load(); got != 0 {
			t.Fatalf("round %d: %d jobs ran after stop() returned", round, got)
		}
	}
}

// unclaimedInQueue drains q and counts jobs nobody ever claimed. Once the
// queue is stopped nothing will drain it again, so an unclaimed job here is
// one whose caller was told "queued" for work that will never run.
func unclaimedInQueue(q *loopQueue) int {
	stranded := 0
	for {
		select {
		case job := <-q.ch:
			if !job.claimed.Load() {
				stranded++
			}
		default:
			return stranded
		}
	}
}

// TestSubmitLoopJob_ConcurrentStopNeverStrandsAJob covers the post-send
// claim-back, which the rest of the suite does not reach: every other
// SubmitLoopJob test either has a live loop or stops the queue before
// submitting, so only the pre-send gate check is exercised.
//
// The window is narrow and real. stop() closes the gate before it drains, so
// a send that lands after the drain has hit its default arm is invisible to
// the drain — the caller has to reclaim it. Without that reclaim the caller
// gets nil for a job nobody will ever run, which for op_dispatch_cell means a
// client's typed-op promise that never settles.
func TestSubmitLoopJob_ConcurrentStopNeverStrandsAJob(t *testing.T) {
	for round := 0; round < 200; round++ {
		eng := newLoopTestEngine()

		const submitters = 32
		var wg sync.WaitGroup
		start := make(chan struct{})
		results := make(chan error, submitters)
		var settled, settledOther atomic.Int32
		settle := func(err error) {
			if errors.Is(err, ErrCellStopped) {
				settled.Add(1)
			} else {
				settledOther.Add(1)
			}
		}
		for i := 0; i < submitters; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results <- eng.SubmitLoopJob(func() error { return nil }, settle)
			}()
		}
		var stopWG sync.WaitGroup
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			<-start
			eng.loopQ.stop()
		}()

		close(start)
		wg.Wait()
		stopWG.Wait()
		close(results)

		accepted := int32(0)
		for err := range results {
			if err == nil {
				accepted++
			} else if !errors.Is(err, ErrCellStopped) && !errors.Is(err, ErrLoopQueueFull) {
				t.Fatalf("round %d: SubmitLoopJob returned %v", round, err)
			}
		}
		if n := unclaimedInQueue(eng.loopQ); n != 0 {
			t.Fatalf("round %d: %d job(s) stranded in a stopped queue with their caller told nil", round, n)
		}
		// Every job a caller was told was queued is settled, once, with
		// ErrCellStopped: no loop ever ran here.
		if got, other := settled.Load(), settledOther.Load(); got != accepted || other != 0 {
			t.Fatalf("round %d: %d accepted jobs, %d settled with ErrCellStopped and %d otherwise",
				round, accepted, got, other)
		}
	}
}

// TestSubmitLoopJob_Settles pins SubmitLoopJob's settle callback, the seam
// DispatchCellRoutedOp answers a client through (MOD-3.3): a job the loop
// runs is settled on the loop goroutine with fn's error, a panicking job with
// the recovered panic, a job still queued when its started loop stops with
// ErrCellStopped, and a job run inline on the loop with fn's error at once.
// A job refused at submit time is never settled: the returned error is its
// answer.
func TestSubmitLoopJob_Settles(t *testing.T) {
	eng := newLoopTestEngine()
	h := newLoopHarness(t, eng, nil, nil, Hooks{})
	h.start()

	type settlement struct {
		err    error
		onLoop bool
	}
	got := make(chan settlement, 8)
	settle := func(err error) { got <- settlement{err, eng.IsLoopGoroutine()} }
	next := func(what string) settlement {
		t.Helper()
		select {
		case s := <-got:
			return s
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: never settled", what)
			return settlement{}
		}
	}

	errFn := errors.New("fn failed")
	if err := eng.SubmitLoopJob(func() error { return errFn }, settle); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if err := eng.SubmitLoopJob(func() error { panic("boom") }, settle); err != nil {
		t.Fatalf("submit: %v", err)
	}
	var inline error
	if err := eng.SubmitLoopJob(func() error {
		return eng.SubmitLoopJob(func() error { return errFn }, func(err error) { inline = err })
	}, settle); err != nil {
		t.Fatalf("submit: %v", err)
	}
	h.tick()
	if s := next("fn error"); !errors.Is(s.err, errFn) || !s.onLoop {
		t.Errorf("job that failed settled with %v (on loop %t), want %v on the loop goroutine", s.err, s.onLoop, errFn)
	}
	if s := next("panic"); s.err == nil || !strings.Contains(s.err.Error(), "boom") {
		t.Errorf("panicking job settled with %v, want the recovered panic", s.err)
	}
	if s := next("inline submitter"); s.err != nil {
		t.Errorf("inline submitter settled with %v, want nil", s.err)
	}
	if !errors.Is(inline, errFn) {
		t.Errorf("job submitted on the loop settled with %v, want %v at once", inline, errFn)
	}

	if err := eng.SubmitLoopJob(func() error {
		t.Error("a job queued when the loop stopped ran")
		return nil
	}, settle); err != nil {
		t.Fatalf("submit: %v", err)
	}
	h.stop()
	if s := next("stopped"); !errors.Is(s.err, ErrCellStopped) {
		t.Errorf("job queued when its loop stopped settled with %v, want ErrCellStopped", s.err)
	}

	refused := false
	if err := eng.SubmitLoopJob(func() error { return nil }, func(error) { refused = true }); !errors.Is(err, ErrCellStopped) {
		t.Fatalf("submit to a stopped loop returned %v, want ErrCellStopped", err)
	}
	if refused || len(got) != 0 {
		t.Error("a job refused at submit time was also settled")
	}
}
