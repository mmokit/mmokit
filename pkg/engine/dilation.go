package engine

import "time"

// defaultDilationFloor is the dilation factor below which a cell is marked
// overloaded when Config.DilationFloor is unset: a cell that runs fewer than
// nine steps in ten slots, sustained over the dilation window, is slow enough
// that its players see slow motion and should be split or moved.
const defaultDilationFloor = 0.9

// dilationLogInterval is the least time between two dilation log lines of one
// loop. A cell flapping around its floor logs at most one onset and one
// recovery per interval; the metrics carry every transition.
const dilationLogInterval = 5 * time.Second

// dilationFloor is cfg's floor, or the default for an unset or nonsensical
// one.
func dilationFloor(cfg Config) float64 {
	if f := cfg.DilationFloor; f > 0 && f <= 1 {
		return f
	}
	return defaultDilationFloor
}

// loopDilation measures a loop's time dilation (ADR-0003 rule 6, endstate
// §4.5). A loop that overruns never catches up: its next step runs in the
// next free slot, and the slots it missed are skipped. The dilation factor is
// steps run ÷ slots elapsed over the last DilationWindow steps, so 1 is a
// cell that steps in every slot and 0.5 one that steps in every other; below
// the floor the cell is overloaded.
//
// Loop goroutine only. It never allocates: the ring is sized once, when the
// loop's schedule is set.
type loopDilation struct {
	ring  []uint64 // slots of the latest steps, oldest at head once full
	head  int
	n     int
	floor float64

	factor     float64
	overloaded bool

	// Logging state: the overloaded state the log last reported, when, and
	// the slots skipped since that line.
	logged       bool
	lastLog      time.Time
	skippedSince uint64
}

// reset sizes the ring for window steps and forgets every step, as a new Run
// starts: a stopped loop's slots say nothing about its next run.
func (d *loopDilation) reset(window int, floor float64) {
	if cap(d.ring) < window+1 {
		d.ring = make([]uint64, window+1)
	}
	d.ring = d.ring[:window+1]
	d.head, d.n = 0, 0
	d.floor = floor
	d.factor, d.overloaded = 1, false
	d.logged, d.lastLog, d.skippedSince = false, time.Time{}, 0
}

// observe records a step in slot and returns how many slots were skipped
// since the previous step. A slot at or before the previous one (only a test
// clock, or a cluster clock stepped back, produces one) skips nothing.
func (d *loopDilation) observe(slot uint64) (skipped uint64) {
	size := len(d.ring)
	if d.n > 0 {
		if prev := d.ring[(d.head+d.n-1)%size]; slot > prev+1 {
			skipped = slot - prev - 1
		}
	}
	if d.n < size {
		d.ring[(d.head+d.n)%size] = slot
		d.n++
	} else {
		d.ring[d.head] = slot
		d.head = (d.head + 1) % size
	}
	d.factor = 1
	if oldest := d.ring[d.head]; d.n > 1 && slot > oldest {
		d.factor = min(float64(d.n-1)/float64(slot-oldest), 1)
	}
	d.overloaded = d.factor < d.floor
	d.skippedSince += skipped
	return skipped
}

// reportDilation logs the onset and the recovery of overload, at most one line
// per dilationLogInterval: a transition inside the interval is reported when
// it ends, if the state still differs from the last line. Steady state costs
// one comparison and no allocation.
func (gl *GameLoop) reportDilation() {
	d := &gl.dilation
	if d.overloaded == d.logged {
		return
	}
	now := gl.now()
	if !d.lastLog.IsZero() && now.Sub(d.lastLog) < dilationLogInterval {
		return
	}
	cell := ""
	if m := gl.engine.Metrics; m != nil {
		cell = m.CellID()
	}
	if d.overloaded {
		gl.engine.Log.Log("engine:loop",
			"[%s] cell overloaded: dilation factor %.3f over the last %d steps is below the %.2f floor; %d slots skipped since the last report, never simulated (time dilation, no catch-up)",
			cell, d.factor, d.n-1, d.floor, d.skippedSince)
	} else {
		gl.engine.Log.Log("engine:loop",
			"[%s] cell dilation recovered: factor %.3f is at or above the %.2f floor; %d slots skipped since the last report",
			cell, d.factor, d.floor, d.skippedSince)
	}
	d.logged, d.lastLog, d.skippedSince = d.overloaded, now, 0
}
