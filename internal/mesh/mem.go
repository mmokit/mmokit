package mesh

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"google.golang.org/protobuf/proto"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// memWireFrames is how many marshalled frames an in-memory link holds between
// its sender and the receiving Handler: the stand-in for gRPC's HTTP/2 flow
// control window. A send blocks only when it is full, so a slow receiver backs
// up the link, then the peer's queue, as it does over gRPC, instead of making
// every SendReliable wait for the remote Handler to return.
const memWireFrames = queueSize

// errPeerGone is what an in-memory link reports once the transport it dialed
// has closed: the analogue of a gRPC stream ending because its server stopped.
var errPeerGone = errors.New("mesh: peer closed")

// MemNet is an in-process network of MemTransports: the registry that
// Connect resolves an address against, as gRPC resolves a TCP address. One
// MemNet serves one process; transports on different MemNets cannot reach
// each other.
type MemNet struct {
	mu        sync.Mutex
	listeners map[string]*MemTransport
	next      int
}

// NewMemNet returns an empty in-process network.
func NewMemNet() *MemNet {
	return &MemNet{listeners: make(map[string]*MemTransport)}
}

// MemConfig configures MemNet.Listen.
type MemConfig struct {
	// ID is this transport's peer ID, presented to every peer it dials.
	ID string
	// Addr is the address to listen on; empty assigns a fresh one, as ":0"
	// does for gRPC. Listening on an address in use fails.
	Addr    string
	Handler Handler
	Logf    Logf
}

// MemTransport is the in-process Transport. Frames cross it as protobuf
// bytes, marshalled on the sender's goroutine and unmarshalled on the
// receiver's, so the receiver owns its copy and a frame gRPC cannot encode
// fails here too.
type MemTransport struct {
	*peerTable
	net     *MemNet
	addr    string
	handler Handler
}

var _ Transport = (*MemTransport)(nil)

// Listen registers a transport on m.
func (m *MemNet) Listen(cfg MemConfig) (*MemTransport, error) {
	if cfg.Handler == nil {
		return nil, fmt.Errorf("mesh listen %q: nil handler", cfg.Addr)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	addr := cfg.Addr
	for addr == "" {
		m.next++
		if candidate := fmt.Sprintf("mem:%d", m.next); m.listeners[candidate] == nil {
			addr = candidate
		}
	}
	if m.listeners[addr] != nil {
		return nil, fmt.Errorf("mesh listen %q: address in use", addr)
	}
	t := &MemTransport{net: m, addr: addr, handler: cfg.Handler}
	t.peerTable = newPeerTable(cfg.ID, cfg.Logf, t.dial)
	m.listeners[addr] = t
	return t, nil
}

func (m *MemNet) lookup(addr string) *MemTransport {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listeners[addr]
}

func (m *MemNet) remove(addr string, t *MemTransport) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listeners[addr] == t {
		delete(m.listeners, addr)
	}
}

// Addr implements Transport.
func (t *MemTransport) Addr() string { return t.addr }

// dial resolves addr on the MemNet and opens a link to the transport there.
func (t *MemTransport) dial(ctx context.Context, peerID, addr string) (link, error) {
	remote := t.net.lookup(addr)
	if remote == nil {
		return nil, fmt.Errorf("mesh open stream %s: no listener at %s", peerID, addr)
	}
	return remote.accept(ctx, t.self)
}

// accept is the server end of a new link from the transport identified as
// from. It starts the one goroutine that hands this link's frames to the
// Handler, as the gRPC server runs one handler goroutine per inbound stream.
func (t *MemTransport) accept(dialCtx context.Context, from string) (link, error) {
	if t.ctx.Err() != nil {
		return nil, fmt.Errorf("mesh open stream: %w", errPeerGone)
	}
	ctx, cancel := context.WithCancel(dialCtx)
	l := &memLink{ctx: ctx, cancel: cancel, remote: t, wire: make(chan []byte, memWireFrames)}
	go t.serve(l, from)
	return l, nil
}

// serve delivers one inbound link's frames in order until either end closes.
func (t *MemTransport) serve(l *memLink, from string) {
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-t.ctx.Done():
			return
		case b := <-l.wire:
			frame := new(meshpb.MeshFrame)
			if err := proto.Unmarshal(b, frame); err != nil {
				// Unreachable: b is proto.Marshal output. Logged rather than
				// trusted, like any decode the receiver did not produce.
				t.logf("[%s] mesh inbound from %s: unmarshal: %v", t.self, from, err)
				continue
			}
			t.handler(from, frame)
		}
	}
}

// Close implements Transport. The address is released first, so a
// transport can listen on it again while this one's peers are reconnecting.
func (t *MemTransport) Close() error {
	t.net.remove(t.addr, t)
	t.shutdown()
	return nil
}

// memLink is one outbound in-memory link: a bounded buffer of marshalled
// frames drained by the remote transport's serve goroutine.
type memLink struct {
	ctx    context.Context
	cancel context.CancelFunc
	remote *MemTransport
	wire   chan []byte
}

// send marshals frame as gRPC's codec would and refuses the same frames
// grpcLink.send does, with ErrUnencodable: one that does not encode (invalid
// UTF-8 in a string field) or exceeds MaxMsgBytes. Either leaves the link
// open.
func (l *memLink) send(frame *meshpb.MeshFrame) error {
	// Check both ends before the select: with room in wire it would pick
	// the send at random over a closed end, accepting a frame nothing will
	// read, where a gRPC stream to a stopped server fails.
	if err := l.ctx.Err(); err != nil {
		return err
	}
	if l.remote.ctx.Err() != nil {
		return errPeerGone
	}
	b, err := proto.Marshal(frame)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnencodable, err)
	}
	if len(b) > MaxMsgBytes {
		return fmt.Errorf("%w: frame of %d bytes exceeds the %d-byte limit", ErrUnencodable, len(b), MaxMsgBytes)
	}
	select {
	case l.wire <- b:
		return nil
	case <-l.ctx.Done():
		return l.ctx.Err()
	case <-l.remote.ctx.Done():
		return errPeerGone
	}
}

func (l *memLink) wait() error {
	select {
	case <-l.ctx.Done():
		return l.ctx.Err()
	case <-l.remote.ctx.Done():
		return errPeerGone
	}
}

func (l *memLink) close() { l.cancel() }
