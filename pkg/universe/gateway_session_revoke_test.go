package universe

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/pkg/authn"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/service"
)

// A revoked session ends the UDP connections bound to it and the UDP keys
// drawn with it, and nothing else: a key is multi-use until it expires, so a
// surviving one would let the client open a fresh UDP session after logout.
// A password change revokes every session but the one it keeps.
func TestGatewayOnSessionsRevokedClosesUDPSessionsAndKeys(t *testing.T) {
	g := newTestBareGateway(t)
	p := &Process{Log: logger.New(), ConnMgr: g.connMgr, gateway: g}
	g.process = p
	uid := uuid.New()
	now := time.Now()

	revoked := g.connMgr.AddTransport(&clientFrameTransport{}, "")
	p.bindUDPSession(revoked, uid.String(), "tester", []byte("sess-a"))
	kept := g.connMgr.AddTransport(&clientFrameTransport{}, "")
	p.bindUDPSession(kept, uid.String(), "tester", []byte("sess-b"))
	keyA, _, _ := p.UDPKeyRegistry().Issue(uid.String(), "tester", []byte("sess-a"), now)
	keyB, _, _ := p.UDPKeyRegistry().Issue(uid.String(), "tester", []byte("sess-b"), now)

	g.onSessionsRevoked(authn.SessionsRevokedEvent{UserID: uid.String(), SessionID: []byte("sess-a")})

	if g.connMgr.Get(revoked) != nil || g.isAuthenticated(revoked) {
		t.Error("the connection bound to the revoked session is still open")
	}
	if g.connMgr.Get(kept) == nil || !g.isAuthenticated(kept) {
		t.Error("logout of one session closed another session's connection")
	}
	if _, err := p.UDPKeyRegistry().Lookup(keyA, now); err == nil {
		t.Error("a UDP key drawn with the revoked session still resolves")
	}
	if _, err := p.UDPKeyRegistry().Lookup(keyB, now); err != nil {
		t.Errorf("the other session's UDP key: %v", err)
	}

	g.onSessionsRevoked(authn.SessionsRevokedEvent{UserID: uid.String(), KeepSessionID: []byte("sess-new")})
	if g.connMgr.Get(kept) != nil {
		t.Error("a password change left a connection on a revoked session open")
	}
	if _, err := p.UDPKeyRegistry().Lookup(keyB, now); err == nil {
		t.Error("a password change left a UDP key of a revoked session")
	}
}

// Covers matches only the named user's sessions, and never a connection
// bound without a session ID (an anonymous one).
func TestSessionsRevokedEventCovers(t *testing.T) {
	one := authn.SessionsRevokedEvent{UserID: "u1", SessionID: []byte("s1")}
	allBut := authn.SessionsRevokedEvent{UserID: "u1", KeepSessionID: []byte("s2")}
	for _, tc := range []struct {
		ev      authn.SessionsRevokedEvent
		user    string
		session string
		want    bool
	}{
		{one, "u1", "s1", true},
		{one, "u1", "s2", false},
		{one, "u2", "s1", false},
		{one, "u1", "", false},
		{allBut, "u1", "s1", true},
		{allBut, "u1", "s2", false},
		{allBut, "u2", "s1", false},
		{allBut, "u1", "", false},
	} {
		var sid []byte
		if tc.session != "" {
			sid = []byte(tc.session)
		}
		if got := tc.ev.Covers(tc.user, sid); got != tc.want {
			t.Errorf("%+v.Covers(%q, %q) = %v, want %v", tc.ev, tc.user, tc.session, got, tc.want)
		}
	}
}

// The revocation reaches gateways in other processes over the services bus:
// it must be wire-eligible and survive the bus's codec.
func TestSessionsRevokedEventCrossesTheWire(t *testing.T) {
	if !service.IsWireEligible(service.EventTypeName[authn.SessionsRevokedEvent]()) {
		t.Fatal("SessionsRevokedEvent is not wire-eligible")
	}
	in := authn.SessionsRevokedEvent{UserID: uuid.NewString(), SessionID: []byte{1, 2, 3}, KeepSessionID: []byte{4}}
	payload, err := ReflectMarshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out authn.SessionsRevokedEvent
	if err := ReflectUnmarshal(payload, &out); err != nil {
		t.Fatal(err)
	}
	if out.UserID != in.UserID || !bytes.Equal(out.SessionID, in.SessionID) || !bytes.Equal(out.KeepSessionID, in.KeepSessionID) {
		t.Fatalf("round trip: got %+v, want %+v", out, in)
	}
}
