package universe

import (
	"math"
	"sync"
	"time"
)

// ClusterClock maintains an offset between this host's local wall clock
// and the coordinator's wall clock, seeded by the RegisterHost handshake
// and refreshed periodically via CoordTimeSync broadcasts over the
// MeshControl stream.
//
// The clock is integer nanoseconds since the Unix epoch, which is also the
// epoch of the cluster's slot grid (ADR-0003): every cell's loop sleeps to
// the slot boundaries of this clock (NewStage wires it into the engine), and
// a step's slot and producer stamp (Engine.StepSlot, Engine.StepTimeMs) are
// the slot it started in, so every cell on every host derives the same tick
// and the same stamp from the same instant. Millisecond readings (Now, the
// CoordTimeSync wire field, StepTimeMs) are exact functions of the
// nanosecond clock, never a second source of truth.
//
// Thread-safe. NowNs() is called from every cell's game-loop goroutine
// by its slot timer once or twice a tick, so the hot path takes the RLock;
// Observe() runs at 10 s cadence under the write lock.
//
// Pre-observation, NowNs() falls back to the local wall clock. Callers
// that require cluster coherence MUST gate on Observed() before acting
// on a reading. The coordinator's initial-sync on RegisterHost is
// the canonical trigger for Observed() flipping to true; no cell on a
// remote host starts its game loop until that flip happens.
type ClusterClock struct {
	mu          sync.RWMutex
	offsetNs    int64 // coordWall - localWall, EMA-smoothed
	initialized bool
	highestSeq  uint64

	// nowFn returns the current local wall clock in nanoseconds since the
	// Unix epoch. Defaults to time.Now().UnixNano; tests can override via
	// SetNowFn to drive the clock deterministically.
	nowFn func() int64
}

// emaAlpha controls how fast the offset EMA tracks a new observation.
// At 10 s broadcast cadence, alpha=0.3 settles within ~3 samples
// (30 s) after a step-change in network latency. First observation
// snaps directly regardless of alpha.
const emaAlpha = 0.3

// clusterEpochNs is the epoch of the cluster's slot grid: the Unix epoch, so
// the grid at 20 Hz is the whole-millisecond grid ticks were quantized to
// before MOD-3.1, and every 20 Hz stamp is unchanged.
const clusterEpochNs = 0

// NewClusterClock returns a fresh, un-initialized cluster clock.
func NewClusterClock() *ClusterClock {
	return &ClusterClock{
		nowFn: func() int64 { return time.Now().UnixNano() },
	}
}

// SetNowFn replaces the local-wall-clock source, in nanoseconds since the
// Unix epoch, used by NowNs() and Observe(). Test-only — production callers
// leave the default in place. Must be called before any goroutine reads from
// the clock.
func (c *ClusterClock) SetNowFn(fn func() int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nowFn = fn
}

// Observed reports whether the clock has received at least one
// CoordTimeSync and is safe to use for cluster-coherent stamping.
func (c *ClusterClock) Observed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.initialized
}

// NowNs returns the current cluster wall clock in nanoseconds since the Unix
// epoch. Before the first Observe, falls back to this host's local wall
// clock.
func (c *ClusterClock) NowNs() int64 {
	return c.nowAt(c.localNowNs())
}

// Now returns the current cluster wall clock in whole milliseconds: NowNs
// truncated. It is what CoordTimeSync carries and what diagnostics read.
func (c *ClusterClock) Now() uint64 {
	return nsToMs(c.NowNs())
}

// localNowNs returns the local-wall-clock reading via the configured
// nowFn (defaults to time.Now().UnixNano; tests can override).
func (c *ClusterClock) localNowNs() int64 {
	c.mu.RLock()
	fn := c.nowFn
	c.mu.RUnlock()
	if fn == nil {
		return time.Now().UnixNano()
	}
	return fn()
}

// Observe incorporates a CoordTimeSync broadcast, which carries the
// coordinator's cluster clock in whole milliseconds. Stale (older seq)
// broadcasts are silently dropped.
func (c *ClusterClock) Observe(coordTimeMs uint64, seq uint64) {
	c.observeAt(coordTimeMs, seq, c.localNowNs())
}

// nowAt is the pure function used for deterministic testing.
func (c *ClusterClock) nowAt(localNs int64) int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.initialized {
		return localNs
	}
	return localNs + c.offsetNs
}

// observeAt is the pure function used for deterministic testing.
// Locks under write lock; drops stale seq.
//
// The sample compares the coordinator's whole milliseconds with the local
// clock truncated to whole milliseconds, so both sides carry the same
// truncation and the offset has no systematic half-millisecond bias. On the
// coordinator itself, and on any host reading the same wall clock, the
// sample is exactly zero and the cluster clock is the local clock to the
// nanosecond.
func (c *ClusterClock) observeAt(coordTimeMs, seq uint64, localNs int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.initialized && seq <= c.highestSeq {
		return
	}
	sample := int64(coordTimeMs)*int64(time.Millisecond) - localNs/int64(time.Millisecond)*int64(time.Millisecond)
	if !c.initialized {
		c.offsetNs = sample
		c.initialized = true
	} else {
		c.offsetNs += int64(math.Round(emaAlpha * float64(sample-c.offsetNs)))
	}
	c.highestSeq = seq
}

// nsToMs converts a cluster-clock reading to whole milliseconds, truncating.
// A reading before the epoch (only a test's clock can produce one) is 0.
func nsToMs(ns int64) uint64 {
	if ns < 0 {
		return 0
	}
	return uint64(ns / int64(time.Millisecond))
}
