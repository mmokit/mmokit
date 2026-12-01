package mesh

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// fakeServerStream is the minimum grpc.ServerStream the interceptor touches.
type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f fakeServerStream) Context() context.Context { return f.ctx }

func incomingCtx(pairs ...string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(pairs...))
}

// TestMeshAuth_InterceptorRejectsWrongAndAbsentSecret pins criteria 2 and 4:
// an unauthenticated stream is refused with codes.Unauthenticated, and a wrong
// secret is refused exactly as firmly as an absent one.
func TestMeshAuth_InterceptorRejectsWrongAndAbsentSecret(t *testing.T) {
	const want = "correct-horse-battery-staple"

	cases := []struct {
		name    string
		ctx     context.Context
		wantErr bool
	}{
		{"correct secret", incomingCtx(secretMDKey, want), false},
		{"wrong secret", incomingCtx(secretMDKey, "nope"), true},
		{"empty secret value", incomingCtx(secretMDKey, ""), true},
		{"key absent", incomingCtx("unrelated", "x"), true},
		{"no metadata at all", context.Background(), true},
		// A prefix of the right secret must not pass: ConstantTimeCompare
		// returns 0 on a length mismatch, but assert it rather than trust it.
		{"prefix of the secret", incomingCtx(secretMDKey, want[:5]), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			handler := func(any, grpc.ServerStream) error { called = true; return nil }

			err := SecretInterceptor(want)(nil, fakeServerStream{ctx: tc.ctx}, nil, handler)

			if tc.wantErr {
				if err == nil {
					t.Fatal("expected the stream to be rejected")
				}
				if got := status.Code(err); got != codes.Unauthenticated {
					t.Fatalf("status code = %v, want %v", got, codes.Unauthenticated)
				}
				if called {
					t.Fatal("handler ran despite rejection — the frame reached the service")
				}
				return
			}
			if err != nil {
				t.Fatalf("expected acceptance, got %v", err)
			}
			if !called {
				t.Fatal("handler did not run on an authenticated stream")
			}
		})
	}
}

// TestMeshAuth_EmptyServerSecretAcceptsEveryone pins criterion 7: a role set
// with no configured secret warns and continues rather than failing closed.
// This is what keeps every distributed test fixture and both dev recipes
// working without a secret.
func TestMeshAuth_EmptyServerSecretAcceptsEveryone(t *testing.T) {
	called := false
	handler := func(any, grpc.ServerStream) error { called = true; return nil }

	err := SecretInterceptor("")(nil, fakeServerStream{ctx: context.Background()}, nil, handler)
	if err != nil {
		t.Fatalf("unenforced interceptor rejected a stream: %v", err)
	}
	if !called {
		t.Fatal("handler did not run under the unenforced posture")
	}
}

// TestMeshAuth_PeerIDRoundTrip pins that the ID a dialer attaches is the ID the
// server reads back, and that an absent ID is "" rather than a wildcard.
func TestMeshAuth_PeerIDRoundTrip(t *testing.T) {
	ctx := OutgoingMD(context.Background(), "s3cret", "host-a")
	md, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		t.Fatal("no outgoing metadata attached")
	}
	if got := md.Get(peerIDMDKey); len(got) != 1 || got[0] != "host-a" {
		t.Fatalf("peer id metadata = %v, want [host-a]", got)
	}

	if got := PeerIDFromContext(incomingCtx(peerIDMDKey, "host-a")); got != "host-a" {
		t.Fatalf("PeerIDFromContext = %q, want host-a", got)
	}
	if got := PeerIDFromContext(context.Background()); got != "" {
		t.Fatalf("PeerIDFromContext with no metadata = %q, want empty", got)
	}
}

// TestMeshAuth_NoSecretStillAttachesPeerID pins the split between the two
// metadata keys, which is subtle enough to have already caused one outage in
// development: the secret decides whether a stream may speak at all, the peer
// ID decides which payload identities its frames may claim.
//
// Withholding the ID when no secret is configured makes every bound arm in
// routeInboundFrame drop, because an empty stream identity is treated as
// unattributable. That silently killed the service event bus in every
// secret-less fixture.
func TestMeshAuth_NoSecretStillAttachesPeerID(t *testing.T) {
	ctx := OutgoingMD(context.Background(), "", "host-a")

	md, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		t.Fatal("no metadata attached at all under the unauthenticated posture")
	}
	if len(md.Get(secretMDKey)) > 0 {
		t.Fatal("attached a secret despite none being configured")
	}
	if got := md.Get(peerIDMDKey); len(got) != 1 || got[0] != "host-a" {
		t.Fatalf("peer id = %v, want [host-a] even with no secret", got)
	}
}
