package metrics

import (
	"math"
	"sync/atomic"
	"time"
)

// CellMetrics collects per-node metrics on the tick hot path.
//
// Write methods (RecordTick) are called from the game loop goroutine.
// Byte counter methods (AddBytesSent/AddBytesRecv) are called from transport
// goroutines via lock-free atomics.
// Read methods (Snapshot) allocate and are intended for low-frequency scraping.
type CellMetrics struct {
	cellID     atomic.Pointer[string]
	tickBudget time.Duration

	// Entity counts — set each tick from game loop.
	realEntities    Gauge
	replicaEntities Gauge
	ghostEntities   Gauge
	connected       Gauge

	// NetID range use — set by the engine on every allocation.
	netIDUsed  Gauge
	netIDRange Gauge

	// Network I/O — atomics, safe from any goroutine.
	bytesSent   Counter
	bytesRecv   Counter
	connections Gauge

	// Inter-node channel traffic — atomics, tracked independently from
	// WebSocket I/O because mesh messaging goes through Go channels and
	// doesn't hit the transport-layer byte counters.
	interNodeBytesSent Counter
	interNodeBytesRecv Counter
	borderFramesSent   Counter
	borderFramesRecv   Counter

	// Client-prediction input-ack loop. Observable in production, not only
	// in the browser dev overlay. Plain counters, no per-player labels — the
	// cardinality has to stay bounded.
	inputAckFramesSent     Counter
	inputSequencesRejected Counter

	// Composite load score — EWMA-smoothed, game loop only.
	loadEWMA     *EWMA
	tickRateEWMA *EWMA // EWMA of the interval between tick starts, in ns
	// lastTickStart is the previous tick's start in UnixNano, 0 before the
	// first tick. Atomic because RecordTick has concurrent callers in tests.
	lastTickStart atomic.Int64

	// systems is the per-system telemetry registered by the game loop
	// (system_ticks.go); nil until the loop's first recorded tick.
	systems atomic.Pointer[systemSeriesSet]

	// Time dilation (endstate §4.5), recorded by the game loop at the start
	// of every step: slots skipped (cumulative), the dilation factor as
	// math.Float64bits (0 before the first step), and the overloaded flag.
	slotsSkipped   Counter
	dilationFactor atomic.Uint64
	overloaded     atomic.Bool

	// Overbudget tick counter (cumulative).
	overbudget Counter
	// Total tick counter for overbudget percentage.
	totalTicks Counter

	// Callbacks injected at construction time (avoids circular imports).
	tickStatsFn    func() TickStats
	networkStatsFn func() (bytesSent, bytesRecv uint64, connCount int)
}

// NewCellMetrics creates a per-node metrics collector.
//
// tickBudget is the loop's scheduled tick period, Engine.TickPeriod. It is
// taken rather than derived from a rate because pkg/engine imports this
// package, so metrics cannot read the engine's tick schedule back, and a
// private division here is exactly the kind of drift CE-008 removed. It is load-bearing: it is the denominator
// of CompositeLoad, which drives split and rebalance decisions.
//
// tickStatsFn returns tick profiling stats (from TickProfile.Stats()).
// networkStatsFn returns cumulative bytes sent/recv and connection count.
// Both callbacks are called only on Snapshot() — not on every tick.
func NewCellMetrics(
	cellID string,
	tickBudget time.Duration,
	tickStatsFn func() TickStats,
	networkStatsFn func() (bytesSent, bytesRecv uint64, connCount int),
) *CellMetrics {
	nm := &CellMetrics{
		tickBudget:     tickBudget,
		loadEWMA:       NewEWMA(0.1),
		tickRateEWMA:   NewEWMA(0.1),
		tickStatsFn:    tickStatsFn,
		networkStatsFn: networkStatsFn,
	}
	nm.SetCellID(cellID)
	return nm
}

// RecordTick is called once per tick from the game loop goroutine.
// Zero-alloc on the hot path.
func (nm *CellMetrics) RecordTick(tickStart time.Time, tickDuration time.Duration, realCount, replicaCount, ghostCount, connectedCount int) {
	// Update entity gauges.
	nm.realEntities.Set(int64(realCount))
	nm.replicaEntities.Set(int64(replicaCount))
	nm.ghostEntities.Set(int64(ghostCount))
	nm.connected.Set(int64(connectedCount))

	// Track overbudget ticks.
	nm.totalTicks.Add(1)
	if tickDuration > nm.tickBudget {
		nm.overbudget.Add(1)
	}

	// CompositeLoad = tick-time saturation. 1.0 = exactly on budget,
	// >1.0 = overloaded. Tick time is the authoritative saturation
	// signal — as entity count grows, per-system cost grows with it.
	tickLoad := float64(tickDuration) / float64(nm.tickBudget)
	nm.loadEWMA.Update(tickLoad)

	// Effective tick rate: the interval between tick starts, not the work
	// time. A cell that does 5 ms of work every 50 ms ticks at 20 Hz.
	start := tickStart.UnixNano()
	if prev := nm.lastTickStart.Swap(start); prev != 0 && start > prev {
		nm.tickRateEWMA.Update(float64(start - prev))
	}
}

// RecordDilation is called once per step from the game loop goroutine, before
// the step's systems run: skipped is the slots skipped since the previous step
// (never simulated; ADR-0003 rule 6), factor is steps run ÷ slots elapsed over
// the loop's dilation window (1 = undilated), and overloaded reports factor
// below the cell's floor (engine.Config.DilationFloor). Zero-alloc.
func (nm *CellMetrics) RecordDilation(skipped uint64, factor float64, overloaded bool) {
	if skipped > 0 {
		nm.slotsSkipped.Add(skipped)
	}
	nm.dilationFactor.Store(math.Float64bits(factor))
	nm.overloaded.Store(overloaded)
}

// AddBytesSent records bytes sent (called from transport goroutines).
func (nm *CellMetrics) AddBytesSent(n int) { nm.bytesSent.Add(uint64(n)) }

// AddBytesRecv records bytes received (called from transport goroutines).
func (nm *CellMetrics) AddBytesRecv(n int) { nm.bytesRecv.Add(uint64(n)) }

// RecordBorderFrameSent is called by NodeViewer.Send once per encoded
// MsgBorderFrame handed to a neighbor's inbox. The byte count is the
// encoded frame size.
func (nm *CellMetrics) RecordBorderFrameSent(bytes int) {
	if nm == nil {
		return
	}
	nm.borderFramesSent.Add(1)
	nm.interNodeBytesSent.Add(uint64(bytes))
}

// RecordBorderFrameRecv is called by Node.processMessage on receiving a
// MsgBorderFrame, after the payload is decoded successfully.
func (nm *CellMetrics) RecordBorderFrameRecv(bytes int) {
	if nm == nil {
		return
	}
	nm.borderFramesRecv.Add(1)
	nm.interNodeBytesRecv.Add(uint64(bytes))
}

// RecordInputAckFrame is called once per replication frame that carries the
// four-byte processed-input-sequence trailer. Together with the rejection
// counter below it makes the client-prediction ACK loop visible in
// production; before this it was observable only in the browser dev overlay.
func (nm *CellMetrics) RecordInputAckFrame() {
	if nm == nil {
		return
	}
	nm.inputAckFramesSent.Add(1)
}

// RecordInputSequenceRejected is called when a client movement command is
// dropped as stale or duplicate. A sustained non-zero rate means clients are
// replaying or reordering input — the symptom that precedes rubber-banding.
func (nm *CellMetrics) RecordInputSequenceRejected() {
	if nm == nil {
		return
	}
	nm.inputSequencesRejected.Add(1)
}

// InputAckSnapshot returns the client-prediction ACK counters as a single
// read-consistent view.
func (nm *CellMetrics) InputAckSnapshot() InputAckSnapshot {
	if nm == nil {
		return InputAckSnapshot{}
	}
	return InputAckSnapshot{
		FramesWithInputAck: nm.inputAckFramesSent.Load(),
		SequencesRejected:  nm.inputSequencesRejected.Load(),
	}
}

// InterNodeSnapshot returns the current inter-node traffic counters as a
// single read-consistent view. Intended for the perf console and
// integration tests.
func (nm *CellMetrics) InterNodeSnapshot() InterNodeSnapshot {
	return InterNodeSnapshot{
		BytesSent:        nm.interNodeBytesSent.Load(),
		BytesRecv:        nm.interNodeBytesRecv.Load(),
		BorderFramesSent: nm.borderFramesSent.Load(),
		BorderFramesRecv: nm.borderFramesRecv.Load(),
	}
}

// Snapshot returns a read-consistent LoadSnapshot. Allocates on read —
// acceptable for scrape intervals (0.1-15 Hz).
func (nm *CellMetrics) Snapshot() LoadSnapshot {
	var tick TickHealthSnapshot
	if nm.tickStatsFn != nil {
		ts := nm.tickStatsFn()
		tick.AvgDuration = ts.Total.Avg
		tick.P50Duration = ts.Total.P50
		tick.P95Duration = ts.Total.P95
		tick.P99Duration = ts.Total.P99
		tick.MaxDuration = ts.Total.Max
	}

	// Effective tick rate from the smoothed interval between tick starts.
	if avgIntervalNs := nm.tickRateEWMA.Value(); avgIntervalNs > 0 {
		tick.EffectiveHz = float64(time.Second) / avgIntervalNs
	}

	total := nm.totalTicks.Load()
	if total > 0 {
		tick.OverbudgetPct = float64(nm.overbudget.Load()) / float64(total)
	}
	tick.DilationFactor = math.Float64frombits(nm.dilationFactor.Load())
	tick.SlotsSkipped = nm.slotsSkipped.Load()
	tick.Overloaded = nm.overloaded.Load()

	// Network stats from callback (reads ConnManager state).
	var net NetworkSnapshot
	if nm.networkStatsFn != nil {
		sent, recv, conns := nm.networkStatsFn()
		net.BytesSent = sent
		net.BytesRecv = recv
		net.Connections = conns
	}

	systems, allocSampling := nm.systemSnapshots()

	return LoadSnapshot{
		CellID: nm.CellID(),
		Tick:   tick,
		Entities: EntitySnapshot{
			Real:      int(nm.realEntities.Load()),
			Replica:   int(nm.replicaEntities.Load()),
			Ghost:     int(nm.ghostEntities.Load()),
			Connected: int(nm.connected.Load()),
		},
		NetID: NetIDSnapshot{
			Used:  uint32(nm.netIDUsed.Load()),
			Range: uint32(nm.netIDRange.Load()),
		},
		Network:             net,
		CompositeLoad:       nm.loadEWMA.Value(),
		Systems:             systems,
		SystemAllocSampling: allocSampling,
		Timestamp:           time.Now(),
	}
}

// SetNetIDUsage records that used of the cell's size-ID NetID range have been
// allocated. Safe from any goroutine.
func (nm *CellMetrics) SetNetIDUsage(used, size uint32) {
	nm.netIDUsed.Set(int64(used))
	nm.netIDRange.Set(int64(size))
}

// TickStatsSnapshot returns detailed per-system tick timing.
// Used by the console perf command for the full breakdown.
func (nm *CellMetrics) TickStatsSnapshot() TickStats {
	if nm.tickStatsFn != nil {
		return nm.tickStatsFn()
	}
	return TickStats{}
}

// CellID returns this metric collector's node identifier.
func (nm *CellMetrics) CellID() string {
	id := nm.cellID.Load()
	if id == nil {
		return ""
	}
	return *id
}

// SetCellID updates the node's identifier (used during cell split/merge).
func (nm *CellMetrics) SetCellID(id string) { nm.cellID.Store(&id) }
