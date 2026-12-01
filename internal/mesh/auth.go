package mesh

import (
	"context"
	"crypto/subtle"
	"crypto/tls"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// secretMDKey carries the shared cluster secret in gRPC call metadata at
// stream open. Lowercase ASCII is required — gRPC lowercases metadata keys,
// so a mixed-case constant would silently never match on the server side — and
// a "-bin" suffix is deliberately avoided because it would force base64.
const secretMDKey = "mmokit-cluster-secret"

// peerIDMDKey carries the sending process's own ID at stream open.
//
// Under a single shared cluster secret this is an assertion, not a proof: any
// peer holding the secret could claim any ID. It buys outsider exclusion and
// per-stream identity consistency — one claimed ID for a stream's lifetime
// instead of a per-frame free-for-all — which is what kills the "one stream,
// many identities" attack and makes logs correlatable. Defending against an
// authenticated peer impersonating another requires per-peer credentials and
// is out of scope for CE-006.
const peerIDMDKey = "mmokit-peer-id"

// OutgoingMD attaches the join credentials to a stream context. Callers pass
// their own process ID; there is no path on which a process legitimately
// claims someone else's.
//
// Metadata rather than PerRPCCredentials on purpose: both mesh services are
// bidi-stream-only and each peer opens exactly one long-lived stream, so this
// costs zero per-frame bytes, and it sidesteps grpc-go's insecure-transport
// validation of credentials that require transport security.
//
// The peer ID is attached even when no secret is configured. The two answer
// different questions — the secret decides whether the stream may speak at
// all, the ID decides which payload identities its frames may claim — and
// payload binding must keep working under criterion 7's warn-and-continue
// posture. Withholding it there would make every bound arm drop, which is how
// this was first caught: the service event bus went silent in every
// secret-less fixture.
func OutgoingMD(ctx context.Context, secret, selfID string) context.Context {
	if selfID != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, peerIDMDKey, selfID)
	}
	if secret != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, secretMDKey, secret)
	}
	return ctx
}

// SecretInterceptor rejects any stream that does not present a matching
// secret.
//
// A stream interceptor alone is sufficient and correct: MeshControl.Control
// and MeshData.Data are the only RPCs on either service and both are bidi
// streaming, so a UnaryInterceptor would be dead code that a later reader
// mistakes for coverage.
//
// An empty want disables enforcement (CE-006 criterion 7: a role set that is
// not self-contained and has no configured secret warns once and continues).
func SecretInterceptor(want string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if want == "" {
			return handler(srv, ss)
		}
		if !secretOK(ss.Context(), want) {
			return status.Error(codes.Unauthenticated, "mesh: cluster secret missing or incorrect")
		}
		return handler(srv, ss)
	}
}

// secretOK compares the presented secret against want in constant time. An
// absent secret takes the same path as a wrong one — the comparison always
// runs — so the two are indistinguishable to a caller measuring latency.
func secretOK(ctx context.Context, want string) bool {
	var got string
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vs := md.Get(secretMDKey); len(vs) > 0 {
			got = vs[0]
		}
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// PeerIDFromContext returns the peer ID a stream claimed at open, or "" when
// it presented none. Callers must treat "" as unattributable rather than as a
// wildcard.
func PeerIDFromContext(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	if vs := md.Get(peerIDMDKey); len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// ClientTLSConfig is the dial-side TLS config for both mesh services.
// InsecureSkipVerify is intentional and load-bearing: there is no CA and no
// certificate distribution, so verification would have nothing to verify
// against. Confidentiality against a passive eavesdropper is what this buys;
// peer identity comes from the cluster secret, not from the certificate.
func ClientTLSConfig() *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // no CA by design; see doc comment
		MinVersion:         tls.VersionTLS12,
	}
}
