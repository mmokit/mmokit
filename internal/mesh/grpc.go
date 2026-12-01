package mesh

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding"
	protoenc "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// GRPCConfig configures ListenGRPC.
type GRPCConfig struct {
	// ID is this process's peer ID, presented to every peer it dials.
	ID string
	// Addr is the listen address; ":0" binds an ephemeral port.
	Addr string
	// TLS is the server-side config. Nil is a programming error, not a
	// plaintext opt-out: every mesh listener is non-plaintext (CE-006
	// criterion 5).
	TLS *tls.Config
	// Secret authenticates inbound streams and is presented on every dial.
	// Empty disables enforcement (CE-006 criterion 7: warn and continue).
	Secret string
	// GracePeriod bounds Close's GracefulStop before a hard stop; zero
	// means 5 s.
	GracePeriod time.Duration
	Handler     Handler
	Logf        Logf
}

// GRPCTransport is the Transport over the MeshData gRPC service. Each
// outbound link is a client stream this process opened; the server end of a
// MeshData stream only reads, so a peer reaches this process over a stream it
// dials itself, and the topology is a full mesh of one-way streams.
type GRPCTransport struct {
	*peerTable
	addr    string
	server  *grpc.Server
	secret  string
	handler Handler
	grace   time.Duration
}

var _ Transport = (*GRPCTransport)(nil)

// ListenGRPC binds cfg.Addr, builds the gRPC server with keepalive and the
// MaxMsgBytes caps, and starts serving MeshData in a goroutine.
func ListenGRPC(cfg GRPCConfig) (*GRPCTransport, error) {
	if cfg.TLS == nil {
		return nil, fmt.Errorf("mesh listen %q: nil TLS config", cfg.Addr)
	}
	if cfg.Handler == nil {
		return nil, fmt.Errorf("mesh listen %q: nil handler", cfg.Addr)
	}
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("mesh listen %q: %w", cfg.Addr, err)
	}
	t := &GRPCTransport{
		addr:    listener.Addr().String(),
		secret:  cfg.Secret,
		handler: cfg.Handler,
		grace:   cfg.GracePeriod,
	}
	if t.grace <= 0 {
		t.grace = 5 * time.Second
	}
	t.peerTable = newPeerTable(cfg.ID, cfg.Logf, t.dial)
	t.server = grpc.NewServer(
		grpc.Creds(credentials.NewTLS(cfg.TLS)),
		grpc.ChainStreamInterceptor(SecretInterceptor(cfg.Secret)),
		grpc.MaxRecvMsgSize(MaxMsgBytes),
		grpc.MaxSendMsgSize(MaxMsgBytes),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    60 * time.Second,
			Timeout: 20 * time.Second,
		}),
		// MinTime must stay below the client's Time, otherwise the server
		// sends GOAWAY too_many_pings. 30s < 60s leaves headroom.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             30 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	meshpb.RegisterMeshDataServer(t.server, &meshDataServer{t: t})

	go func() {
		if err := t.server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.logf("[%s] mesh grpc serve: %v", t.self, err)
		}
	}()
	return t, nil
}

// Addr implements Transport: the bound listen address (the real port when
// cfg.Addr was ":0").
func (t *GRPCTransport) Addr() string { return t.addr }

// dial opens a client stream to addr presenting this process's ID and
// secret.
func (t *GRPCTransport) dial(ctx context.Context, peerID, addr string) (link, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(credentials.NewTLS(ClientTLSConfig())),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                60 * time.Second,
			Timeout:             20 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(MaxMsgBytes),
			grpc.MaxCallRecvMsgSize(MaxMsgBytes),
			grpc.ForceCodecV2(meshCodec{}),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("mesh dial %s: %w", addr, err)
	}
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := meshpb.NewMeshDataClient(conn).Data(OutgoingMD(streamCtx, t.secret, t.self))
	if err != nil {
		cancel()
		_ = conn.Close()
		return nil, fmt.Errorf("mesh open stream %s: %w", peerID, err)
	}
	return &grpcLink{t: t, peerID: peerID, conn: conn, stream: stream, cancel: cancel}, nil
}

// Close implements Transport. It works around grpc-go#2888 (GracefulStop
// hangs with active bidi streams) by cancelling the outbound streams first,
// then racing GracefulStop against the grace period and falling back to Stop.
func (t *GRPCTransport) Close() error {
	t.shutdown()
	stopped := make(chan struct{})
	go func() {
		t.server.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(t.grace):
		t.logf("[%s] mesh grpc hard-stop after GracefulStop timeout", t.self)
		t.server.Stop()
		<-stopped
	}
	return nil
}

// grpcLink is one outbound MeshData client stream. grpc-go's ClientStream.Send
// is not safe for concurrent use; peerTable's single sender goroutine per
// peer is the upstream-recommended pattern. Send and Recv on one stream may
// run concurrently.
type grpcLink struct {
	t      *GRPCTransport
	peerID string
	conn   *grpc.ClientConn
	stream meshpb.MeshData_DataClient
	cancel context.CancelFunc
}

// send encodes frame before the stream sees it. grpc-go ends a client stream
// on any error its SendMsg raises, a marshal error or an oversized message
// included, so encoding inside SendMsg would turn one bad frame into a failed
// link and lose every frame queued behind it. Encoded here, such a frame fails
// alone with ErrUnencodable; the bytes then pass through meshCodec, so the
// frame is still marshalled exactly once.
func (l *grpcLink) send(frame *meshpb.MeshFrame) error {
	data, err := protoCodec.Marshal(frame)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnencodable, err)
	}
	if n := data.Len(); n > MaxMsgBytes {
		data.Free()
		return fmt.Errorf("%w: frame of %d bytes exceeds the %d-byte limit", ErrUnencodable, n, MaxMsgBytes)
	}
	// SendMsg owns data from here and frees it once written.
	return l.stream.SendMsg(&encodedFrame{data: data})
}

// protoCodec is gRPC's standard protobuf codec: the encoding every MeshData
// stream would otherwise use.
var protoCodec = encoding.GetCodecV2(protoenc.Name)

// encodedFrame is a MeshFrame that grpcLink.send has already encoded.
type encodedFrame struct{ data mem.BufferSlice }

// meshCodec is the codec of the client end of a MeshData stream. It passes an
// encodedFrame's bytes through and hands everything else (the stream's Recv)
// to protoCodec. Its name is protoCodec's, so the server end decodes with the
// standard codec.
type meshCodec struct{}

func (meshCodec) Marshal(v any) (mem.BufferSlice, error) {
	if f, ok := v.(*encodedFrame); ok {
		return f.data, nil
	}
	return protoCodec.Marshal(v)
}

func (meshCodec) Unmarshal(data mem.BufferSlice, v any) error { return protoCodec.Unmarshal(data, v) }

func (meshCodec) Name() string { return protoCodec.Name() }

// wait runs Recv until the stream ends. The server end of a MeshData stream
// never sends, so production frames never arrive here; one that did would be
// attributed to the identity this process dialed, which is known without any
// wire assertion. Recv failing is how a peer that went away (TCP reset,
// HTTP/2 GOAWAY, keepalive timeout) is noticed.
func (l *grpcLink) wait() error {
	for {
		frame, err := l.stream.Recv()
		if err != nil {
			if l.unexpected(err) {
				l.t.logf("[%s] peer %s recv error: %v", l.t.self, l.peerID, err)
			}
			return err
		}
		l.t.handler(l.peerID, frame)
	}
}

// unexpected reports whether a Recv error is worth logging rather than an
// expected teardown: EOF, a cancelled stream or transport, or Unavailable
// while shutting down.
func (l *grpcLink) unexpected(err error) bool {
	if errors.Is(err, io.EOF) || l.stream.Context().Err() != nil {
		return false
	}
	switch status.Code(err) {
	case codes.Canceled, codes.Unavailable:
		return false
	}
	return true
}

func (l *grpcLink) close() {
	l.cancel()
	_ = l.conn.Close()
}

// meshDataServer is the server end of MeshData: it reads inbound streams and
// hands each frame to the transport's Handler. It never sends.
type meshDataServer struct {
	meshpb.UnimplementedMeshDataServer
	t *GRPCTransport
}

// Data serves one inbound stream. The peer identity is captured ONCE, before
// the loop, straight off the stream context the secret interceptor already
// checked. It is constant for the stream's lifetime by construction, which is
// the property that kills the "one stream, many identities" attack: a peer
// cannot vary who it claims to be from frame to frame. Under one shared
// cluster secret it is an assertion authenticated only as "holds the secret",
// not a proof of identity between members.
func (s *meshDataServer) Data(stream meshpb.MeshData_DataServer) error {
	senderID := PeerIDFromContext(stream.Context())
	for {
		frame, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		s.t.handler(senderID, frame)
	}
}
