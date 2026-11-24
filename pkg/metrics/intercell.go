package metrics

// RetainedDropReason says why a message a sender had retained for a cell inbox
// was discarded instead of delivered. The set is fixed, so the dropped-message
// family has a constant number of series.
type RetainedDropReason uint8

const (
	// RetainedDropDestStopped: the destination cell's loop has exited or
	// faulted, so nothing will ever drain its inbox. A message put there
	// would have been lost the same way.
	RetainedDropDestStopped RetainedDropReason = iota
	// RetainedDropDestRenamed: a handoff addressed to a cell ID the
	// destination no longer has (a merge renamed it). Delivering it would
	// ack from the wrong ID; the source retries against the current one.
	RetainedDropDestRenamed
	// RetainedDropAbandoned: a handoff the source abandoned (its destination
	// left the topology), withdrawn so no stale copy can be accepted later.
	RetainedDropAbandoned
	// RetainedDropOverflow: a lossy message (a cross-cell action) refused
	// because its destination's retained queue was at its cap.
	RetainedDropOverflow
	// RetainedDropSenderStopped: the sender stopped with messages still
	// retained — handoffs, which must not outlive their source, and anything
	// its destination did not take before the exit deadline.
	RetainedDropSenderStopped

	numRetainedDropReasons
)

func (r RetainedDropReason) String() string {
	switch r {
	case RetainedDropDestStopped:
		return "dest_stopped"
	case RetainedDropDestRenamed:
		return "dest_renamed"
	case RetainedDropAbandoned:
		return "abandoned"
	case RetainedDropOverflow:
		return "overflow"
	case RetainedDropSenderStopped:
		return "sender_stopped"
	}
	return "unknown"
}

// InterCellMetrics tracks sends into cell inboxes that found the inbox full and
// were retained by their sender instead of blocking it (MOD-0.22).
//
// Process-wide and unlabelled by cell on purpose: the destinations are
// created and retired by split, merge and migrate, so a per-cell series set
// would grow with topology churn. The per-destination detail is in the
// mesh:msg high-water log lines.
type InterCellMetrics struct {
	retainedDepth Gauge
	retained      Counter
	dropped       [numRetainedDropReasons]Counter
}

// RecordRetained counts one message queued behind a full inbox.
func (m *InterCellMetrics) RecordRetained() {
	m.retained.Add(1)
	m.retainedDepth.Add(1)
}

// RecordReleased lowers the depth by n messages that left a retained queue,
// delivered or dropped.
func (m *InterCellMetrics) RecordReleased(n int) { m.retainedDepth.Add(-int64(n)) }

// RecordDropped counts n messages discarded for reason. It does not move the
// depth: a dropped message that was retained is also released.
func (m *InterCellMetrics) RecordDropped(reason RetainedDropReason, n int) {
	if reason >= numRetainedDropReasons || n <= 0 {
		return
	}
	m.dropped[reason].Add(uint64(n))
}

// Retained reports how many messages have ever been retained.
func (m *InterCellMetrics) Retained() uint64 { return m.retained.Load() }

// Dropped reports the messages dropped for one reason.
func (m *InterCellMetrics) Dropped(reason RetainedDropReason) uint64 {
	if reason >= numRetainedDropReasons {
		return 0
	}
	return m.dropped[reason].Load()
}

// InterCellDrop is one series of the dropped-message family.
type InterCellDrop struct {
	Reason RetainedDropReason
	Count  uint64
}

// InterCellSnapshot is a scrape-time copy of InterCellMetrics.
type InterCellSnapshot struct {
	RetainedDepth int64
	Retained      uint64
	Dropped       []InterCellDrop // every reason, zeros included
}

// Snapshot copies the counters.
func (m *InterCellMetrics) Snapshot() InterCellSnapshot {
	s := InterCellSnapshot{
		RetainedDepth: m.retainedDepth.Load(),
		Retained:      m.retained.Load(),
		Dropped:       make([]InterCellDrop, 0, numRetainedDropReasons),
	}
	for r := range numRetainedDropReasons {
		s.Dropped = append(s.Dropped, InterCellDrop{Reason: r, Count: m.dropped[r].Load()})
	}
	return s
}

// processInterCell is the one tally per process, a singleton for the reason
// processIngress is: the senders (cell bridges, the embedded gateway) have no
// common owner that a scrape can reach. Tests sharing a binary assert on
// deltas.
var processInterCell InterCellMetrics

// InterCell returns the process-wide retained-send tally.
func InterCell() *InterCellMetrics { return &processInterCell }
