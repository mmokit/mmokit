package mesh

import (
	"context"
	"errors"
	"testing"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// blockedLink accepts a connection but never completes a write, standing in
// for a peer whose flow-control window never opens.
type blockedLink struct {
	closed chan struct{}
}

func newBlockedLink() *blockedLink { return &blockedLink{closed: make(chan struct{})} }

func (l *blockedLink) send(*meshpb.MeshFrame) error {
	<-l.closed
	return context.Canceled
}

func (l *blockedLink) wait() error {
	<-l.closed
	return context.Canceled
}

func (l *blockedLink) close() {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
}

// TestSendReliablePostEnqueueTimeoutIsIndeterminate: a frame that was queued
// but never written within the deadline is reported as indeterminate, never
// as backpressure — the caller cannot know whether it will still arrive.
func TestSendReliablePostEnqueueTimeoutIsIndeterminate(t *testing.T) {
	pt := newPeerTable("a", nil, func(context.Context, string, string) (link, error) {
		return newBlockedLink(), nil
	})
	t.Cleanup(pt.shutdown)
	if err := pt.Connect("b", "addr-b", PeerNode); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	err := pt.SendReliable("b", &meshpb.MeshFrame{DestCellId: "cell_0_0"})
	if !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("SendReliable = %v, want ErrIndeterminate", err)
	}
	if errors.Is(err, ErrBackpressure) {
		t.Fatalf("post-enqueue timeout misclassified as backpressure: %v", err)
	}
}

// TestConnectRacingShutdownReturnsClosed covers the window between a dial
// succeeding and the peer being written into the map: shutdown runs in
// between (here, inside the dial), nils the map, and Connect must report
// ErrClosed and release the link rather than write a nil map. That write once
// panicked about one run in three under -race.
func TestConnectRacingShutdownReturnsClosed(t *testing.T) {
	l := newBlockedLink()
	var pt *peerTable
	pt = newPeerTable("a", nil, func(context.Context, string, string) (link, error) {
		pt.shutdown()
		return l, nil
	})
	if err := pt.Connect("b", "addr-b", PeerNode); !errors.Is(err, ErrClosed) {
		t.Fatalf("Connect = %v, want ErrClosed", err)
	}
	select {
	case <-l.closed:
	default:
		t.Fatal("the dialed link was not closed")
	}
}
