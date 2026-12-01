package universe

import (
	"context"
	stdnet "net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/test/bufconn"
)

// MeshControl's in-memory listener. A process that runs the coordinator with
// a gateway or a host serves MeshControl on it. Its own gateway dials it with
// the meshGatewayClient a standalone gateway runs over TCP (MOD-2.5b), and
// each of its own hosts with the meshControlClient a remote host runs
// (MOD-2.5c), so a single process exercises the distributed control path
// rather than a shortcut beside it.

// inprocControlTarget is the gRPC target the in-process gateway and hosts
// dial. The passthrough scheme hands the address to the bufconn dialer
// unresolved.
const inprocControlTarget = "passthrough:///inproc-meshcontrol"

// inprocControlBufSize is the bufconn pipe buffer, the in-memory analogue of
// a socket buffer.
const inprocControlBufSize = 1 << 20

// inprocControlAddr is the remote address of every connection accepted on the
// in-memory listener. Its type, not its text, marks a stream as coming from
// inside this process (inprocControlPeer).
type inprocControlAddr struct{}

func (inprocControlAddr) Network() string { return "inproc" }
func (inprocControlAddr) String() string  { return "inproc-meshcontrol" }

// inprocControlListener wraps the bufconn listener so each accepted
// connection reports inprocControlAddr as its remote address.
type inprocControlListener struct {
	*bufconn.Listener
}

// Accept implements net.Listener.
func (l inprocControlListener) Accept() (stdnet.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return inprocControlConn{conn}, nil
}

// inprocControlConn is a connection accepted on the in-memory listener.
type inprocControlConn struct {
	stdnet.Conn
}

// RemoteAddr implements net.Conn.
func (inprocControlConn) RemoteAddr() stdnet.Addr { return inprocControlAddr{} }

// inprocControlDialer is the dial option that connects a client to this
// process's in-memory MeshControl listener in place of a network dial.
func (c *Process) inprocControlDialer() grpc.DialOption {
	return grpc.WithContextDialer(func(ctx context.Context, _ string) (stdnet.Conn, error) {
		return c.controlInproc.DialContext(ctx)
	})
}

// inprocControlPeer reports whether a MeshControl stream arrived on this
// process's in-memory listener. gRPC records the accepted connection's
// remote address as the stream's peer, through the TLS handshake.
func inprocControlPeer(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return false
	}
	_, in := p.Addr.(inprocControlAddr)
	return in
}
