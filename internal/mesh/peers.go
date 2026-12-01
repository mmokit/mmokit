package mesh

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// link is one open outbound connection to a peer, as an implementation
// provides it. peerTable owns the queue in front of it and the goroutines
// that drive it.
type link interface {
	// send writes one frame, blocking while the link applies flow control.
	// An error wrapping ErrUnencodable means this frame could not be encoded
	// and the link was not touched; any other error means the link is
	// unusable.
	send(frame *meshpb.MeshFrame) error
	// wait blocks until the link fails or is closed and returns why.
	wait() error
	// close releases the link. It is idempotent and unblocks send and wait.
	close()
}

// dialFunc opens a link to peerID at addr. ctx is the transport's lifetime.
type dialFunc func(ctx context.Context, peerID, addr string) (link, error)

// peer is one outbound link plus the queue and sender goroutine in front of
// it. Exactly one sender goroutine drains outQ, so frames reach the link in
// queue order.
type peer struct {
	Peer
	link link
	outQ chan outbound
	done chan struct{} // closed when the sender goroutine exits
}

// outbound is a queue entry. When result is non-nil the sender goroutine
// writes the link's send error into it, which is how SendReliable learns the
// outcome; SendLossy and SendOrdered leave it nil.
type outbound struct {
	frame  *meshpb.MeshFrame
	result chan<- error
}

// peerTable is the part of a Transport both implementations share: the peer
// map, per-peer queues, the send methods, failure handling and reconnect.
// Keeping it in one place is what makes the two transports' ordering and
// backpressure identical by construction rather than by parallel upkeep.
//
// Concurrency: the peers map is guarded by mu (reads RLock; Connect,
// Disconnect, peerDied and shutdown Lock). It is nil once the table has shut
// down.
type peerTable struct {
	self string
	logf Logf
	dial dialFunc

	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.RWMutex
	peers map[string]*peer
}

func newPeerTable(self string, logf Logf, dial dialFunc) *peerTable {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &peerTable{
		self:   self,
		logf:   logf,
		dial:   dial,
		ctx:    ctx,
		cancel: cancel,
		peers:  make(map[string]*peer),
	}
}

// Connect implements Transport.
//
// Idempotent for an unchanged {address, kind}: replacing the link on every
// PeerList broadcast (host or gateway register, rebalance, crash
// reassignment) once tore down live streams and dropped the frames queued on
// them, which showed as client blackouts under a standalone gateway, where
// every replication frame rides the link.
func (pt *peerTable) Connect(peerID, addr string, kind PeerKind) error {
	pt.mu.RLock()
	closed := pt.peers == nil
	existing, ok := pt.peers[peerID]
	pt.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	if ok && existing.Addr == addr && existing.Kind == kind {
		return nil
	}

	l, err := pt.dial(pt.ctx, peerID, addr)
	if err != nil {
		return err
	}
	p := &peer{
		Peer: Peer{ID: peerID, Addr: addr, Kind: kind},
		link: l,
		outQ: make(chan outbound, queueSize),
		done: make(chan struct{}),
	}

	pt.mu.Lock()
	if pt.peers == nil {
		// Shutdown ran while we were dialing. It nils the map under this
		// lock, so this is the one race-free place to check, and the dial is
		// slow enough that the window is real: reconnect's ctx check runs
		// before the dial, so a peer that died just before shutdown reliably
		// arrives here afterwards. Writing the nil map used to panic.
		pt.mu.Unlock()
		l.close()
		return ErrClosed
	}
	if old, ok := pt.peers[peerID]; ok {
		old.link.close()
	}
	pt.peers[peerID] = p
	pt.mu.Unlock()

	go pt.runSender(p)
	go pt.runWatcher(p)
	pt.logf("[%s] connected peer %s (%s, kind=%d)", pt.self, peerID, addr, kind)
	return nil
}

// runSender drains p.outQ onto the link in arrival order. It exits when the
// transport closes or a send fails; a failed send removes the peer and starts
// a reconnect through peerDied. A frame that cannot be encoded is not a link
// failure: it is dropped and logged, and the frames behind it go out.
func (pt *peerTable) runSender(p *peer) {
	defer close(p.done)
	for {
		select {
		case <-pt.ctx.Done():
			return
		case of := <-p.outQ:
			err := p.link.send(of.frame)
			if of.result != nil {
				of.result <- err
			}
			if errors.Is(err, ErrUnencodable) {
				pt.logf("[%s] peer %s: dropped one frame (%s): %v", pt.self, p.ID, frameKind(of.frame), err)
				continue
			}
			if err != nil {
				if pt.ctx.Err() == nil {
					pt.logf("[%s] peer %s send error: %v", pt.self, p.ID, err)
				}
				pt.peerDied(p, err)
				return
			}
		}
	}
}

// runWatcher waits for the link to fail and hands the peer to peerDied, so a
// peer that goes away while nothing is being sent to it is still noticed and
// reconnected rather than left dead until the next PeerList.
func (pt *peerTable) runWatcher(p *peer) {
	pt.peerDied(p, p.link.wait())
}

// peerDied removes p if it is still the live entry for its ID and starts a
// reconnect. A peer already replaced by a newer Connect, or removed by
// Disconnect, is only closed: there is nothing to reconnect.
func (pt *peerTable) peerDied(p *peer, reason error) {
	pt.mu.Lock()
	current, ok := pt.peers[p.ID]
	live := ok && current == p
	if live {
		delete(pt.peers, p.ID)
	}
	pt.mu.Unlock()

	p.link.close()
	if !live || pt.ctx.Err() != nil {
		return
	}
	pt.logf("[%s] peer %s died (%v) — auto-reconnect to %s", pt.self, p.ID, reason, p.Addr)
	go pt.reconnect(p.Peer)
}

// reconnect retries Connect with exponential backoff until the peer is
// reachable again or the transport closes. It stops early when an entry for
// the same ID reappears (a PeerList or a racing reconnect got there first).
func (pt *peerTable) reconnect(target Peer) {
	backoff := 100 * time.Millisecond
	const maxBackoff = 5 * time.Second
	for {
		if pt.ctx.Err() != nil {
			return
		}
		pt.mu.RLock()
		_, exists := pt.peers[target.ID]
		pt.mu.RUnlock()
		if exists {
			return
		}
		err := pt.Connect(target.ID, target.Addr, target.Kind)
		switch {
		case err == nil:
			pt.logf("[%s] reconnected to %s (%s)", pt.self, target.ID, target.Addr)
			return
		case errors.Is(err, ErrClosed):
			return
		}
		pt.logf("[%s] reconnect to %s (%s) failed: %v — retrying in %s", pt.self, target.ID, target.Addr, err, backoff)
		select {
		case <-time.After(backoff):
		case <-pt.ctx.Done():
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// Disconnect implements Transport. It is the graceful removal PeerList
// reconciliation uses; unlike a link failure it never reconnects.
func (pt *peerTable) Disconnect(peerID string) {
	pt.mu.Lock()
	p, ok := pt.peers[peerID]
	if ok {
		delete(pt.peers, peerID)
	}
	pt.mu.Unlock()
	if ok {
		p.link.close()
	}
}

// Peers implements Transport.
func (pt *peerTable) Peers() []Peer {
	pt.mu.RLock()
	out := make([]Peer, 0, len(pt.peers))
	for _, p := range pt.peers {
		out = append(out, p.Peer)
	}
	pt.mu.RUnlock()
	slices.SortFunc(out, func(a, b Peer) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (pt *peerTable) lookup(peerID string) *peer {
	pt.mu.RLock()
	defer pt.mu.RUnlock()
	return pt.peers[peerID]
}

// SendLossy implements Transport. Border frames use it: the receiver's
// periodic forced resync recovers a dropped frame.
func (pt *peerTable) SendLossy(peerID string, frame *meshpb.MeshFrame) bool {
	p := pt.lookup(peerID)
	if p == nil {
		return false
	}
	select {
	case p.outQ <- outbound{frame: frame}:
		return true
	default:
		return false
	}
}

// SendOrdered implements Transport. It sits between SendLossy and
// SendReliable: replication frames need their order (the client's baselines
// depend on it), but a cell loop cannot wait for the remote write. A stalled
// link is invisible to the caller until the queue itself fills.
func (pt *peerTable) SendOrdered(peerID string, frame *meshpb.MeshFrame) error {
	p := pt.lookup(peerID)
	if p == nil {
		return fmt.Errorf("%w: no peer %q", ErrNoRoute, peerID)
	}
	deadline := time.NewTimer(sendDeadline)
	defer deadline.Stop()
	select {
	case p.outQ <- outbound{frame: frame}:
		return nil
	case <-deadline.C:
		return fmt.Errorf("%w: peer %q queue backpressure", ErrBackpressure, peerID)
	case <-pt.ctx.Done():
		return pt.ctx.Err()
	}
}

// SendReliable implements Transport. Handoff, action, assignment and
// transfer frames use it. It blocks the caller for up to the send deadline in
// each of its two phases.
func (pt *peerTable) SendReliable(peerID string, frame *meshpb.MeshFrame) error {
	p := pt.lookup(peerID)
	if p == nil {
		return fmt.Errorf("%w: no peer %q", ErrNoRoute, peerID)
	}
	result := make(chan error, 1)
	deadline := time.NewTimer(sendDeadline)
	defer deadline.Stop()

	select {
	case p.outQ <- outbound{frame: frame, result: result}:
	case <-deadline.C:
		return fmt.Errorf("%w: peer %q queue backpressure", ErrBackpressure, peerID)
	case <-pt.ctx.Done():
		return pt.ctx.Err()
	}

	select {
	case err := <-result:
		if errors.Is(err, ErrUnencodable) {
			// Definite: the frame never reached the link.
			return fmt.Errorf("peer %q: %w", peerID, err)
		}
		if err != nil {
			return fmt.Errorf("%w: peer %q send: %w", ErrIndeterminate, peerID, err)
		}
		return nil
	case <-deadline.C:
		return fmt.Errorf("%w: peer %q send deadline", ErrIndeterminate, peerID)
	case <-pt.ctx.Done():
		return fmt.Errorf("%w: peer %q shutdown after enqueue: %w", ErrIndeterminate, peerID, pt.ctx.Err())
	}
}

// shutdown cancels the transport, closes every link and gives each sender
// goroutine a short window to exit. Later Connects return ErrClosed and later
// sends ErrNoRoute.
func (pt *peerTable) shutdown() {
	pt.cancel()
	pt.mu.Lock()
	peers := pt.peers
	pt.peers = nil
	pt.mu.Unlock()
	for _, p := range peers {
		p.link.close()
	}
	for _, p := range peers {
		select {
		case <-p.done:
		case <-time.After(500 * time.Millisecond):
			// A wedged sender; the implementation's own teardown frees it.
		}
	}
}

// frameKind names a frame's payload variant for a log line, without the
// payload: the log must not repeat the bytes that failed to encode.
func frameKind(frame *meshpb.MeshFrame) string {
	if frame == nil || frame.Msg == nil {
		return "empty"
	}
	return fmt.Sprintf("%T", frame.Msg)
}
