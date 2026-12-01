// Package mesh is the peer transport that carries MeshData frames
// (meshpb.MeshFrame) between the processes of a cluster: hosts, gateways and
// service hosts.
//
// Transport is the one interface; there are two implementations with the same
// observable semantics. GRPCTransport runs over the MeshData gRPC service with
// TLS and the cluster secret. MemTransport runs inside one process over a
// MemNet: it serializes every frame through protobuf exactly as gRPC does, so
// a frame that gRPC would refuse, or a receiver that mutates what it is handed,
// behaves the same in both. Both share one peer table (peerTable), which owns
// the per-peer queues, ordering, backpressure and reconnect behaviour; the
// implementations differ only in how a link to a peer is opened, written and
// watched. TestInMemoryTransportMatchesGRPCSemantics runs one conformance
// suite against both.
//
// The semantics, which the suite pins:
//
//   - A link is directional. Connect opens an outbound link to a peer; the
//     peer sees inbound frames from every process that connected to it, and
//     must Connect back to send the other way.
//   - Each peer has one outbound queue of depth queueSize drained by one
//     sender goroutine, so frames reach a peer in the order they were
//     accepted, whichever Send method accepted them.
//   - The receiving Handler runs on one goroutine per inbound link: serially
//     for one sender, concurrently across senders.
//   - The sender's identity is fixed when the link opens (the peer ID the
//     dialer presents) and is passed to the Handler with every frame. No
//     frame carries it. An empty ID is unattributable, never a wildcard.
//   - SendLossy never blocks: it drops when the queue is full. SendOrdered
//     waits up to sendDeadline for queue space, then fails with
//     ErrBackpressure. SendReliable additionally waits for the frame to be
//     written to the link and fails with ErrIndeterminate when that does not
//     happen within the same deadline. A peer that is not connected fails
//     with ErrNoRoute.
//   - A frame that cannot be encoded (invalid UTF-8 in a proto3 string
//     field, or larger than MaxMsgBytes) fails alone: it is dropped and
//     logged, SendReliable reports ErrUnencodable, and the link and the
//     frames queued around it are untouched. Both implementations encode
//     before the frame reaches the link, so neither lets one bad payload
//     (a username, say) cost a peer its queue.
//   - A link that fails (the peer went away, or a frame could not be
//     written) removes the peer and reconnects with backoff until the peer
//     is reachable at the same address again. Disconnect removes a peer
//     without reconnecting. Frames still queued for a removed peer are lost.
package mesh

import (
	"errors"
	"time"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

const (
	// queueSize is the depth of each peer's outbound queue.
	queueSize = 256
	// sendDeadline bounds how long SendOrdered and SendReliable wait.
	sendDeadline = 250 * time.Millisecond
	// MaxMsgBytes is the largest frame a mesh link carries: the gRPC
	// send and receive cap on every mesh stream, MeshControl included.
	MaxMsgBytes = 16 << 20
)

var (
	// ErrNoRoute reports a send to a peer that is not connected.
	ErrNoRoute = errors.New("no peer route")
	// ErrBackpressure reports a send that found the peer's queue full for
	// the whole send deadline. The frame was not queued.
	ErrBackpressure = errors.New("mesh peer backpressure")
	// ErrIndeterminate reports a SendReliable whose frame was queued but
	// not confirmed written: it may or may not reach the peer.
	ErrIndeterminate = errors.New("mesh peer send outcome indeterminate")
	// ErrUnencodable reports a frame that could not be encoded for the
	// wire. It was dropped before reaching the link, so it definitely did
	// not arrive, and the link is unaffected.
	ErrUnencodable = errors.New("mesh frame cannot be encoded")
	// ErrClosed is returned by Connect once the transport has closed.
	// Callers that retry must treat it as terminal.
	ErrClosed = errors.New("mesh: transport closed")
)

// PeerKind distinguishes node peers (processes that own cells) from gateway
// peers (processes that terminate client connections). Peer IDs share one
// namespace whatever the kind; the kind lets PeerList reconciliation tell
// which peers it manages.
type PeerKind uint8

const (
	PeerNode    PeerKind = iota // another game server process
	PeerGateway                 // a client-terminating gateway process
)

// Peer describes one outbound link.
type Peer struct {
	ID   string
	Addr string
	Kind PeerKind
}

// Handler receives every inbound frame. senderID is the identity the sending
// process presented when it opened the link ("" when it presented none). The
// frame is the receiver's own copy; the Handler may modify it.
type Handler func(senderID string, frame *meshpb.MeshFrame)

// Logf writes one transport log line. The caller chooses the category.
type Logf func(format string, args ...any)

// Transport sends meshpb frames to named peers and delivers inbound frames to
// the Handler it was built with. Every method is safe for concurrent use.
type Transport interface {
	// Addr is the address peers pass to Connect to reach this transport.
	Addr() string
	// Connect opens an outbound link to peerID at addr. It is a no-op when
	// a link with the same address and kind is already open, so a live
	// link and its queued frames survive a repeated PeerList; a different
	// address or kind replaces the link.
	Connect(peerID, addr string, kind PeerKind) error
	// Disconnect closes the link to peerID without reconnecting. Unknown
	// peers are ignored.
	Disconnect(peerID string)
	// Peers lists the open outbound links, sorted by ID.
	Peers() []Peer
	// SendLossy queues frame without blocking and reports whether it was
	// queued.
	SendLossy(peerID string, frame *meshpb.MeshFrame) bool
	// SendOrdered queues frame, waiting up to the send deadline for room.
	SendOrdered(peerID string, frame *meshpb.MeshFrame) error
	// SendReliable queues frame and waits until it is written to the link.
	SendReliable(peerID string, frame *meshpb.MeshFrame) error
	// Close tears down every link and stops accepting inbound frames.
	Close() error
}
