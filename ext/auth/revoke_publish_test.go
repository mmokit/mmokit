package auth

import (
	"bytes"
	"context"
	"net/netip"
	"testing"

	"github.com/mmokit/mmokit/pkg/authn"
	"github.com/mmokit/mmokit/pkg/service"
)

// Logout and a password change publish the revocation the gateways act on,
// naming sessions by the ID Resolve hands the gateway (the token's hash),
// never by token.
func TestRevocationsPublishSessionIDs(t *testing.T) {
	s, _ := newTestService(t)
	bus := service.NewBus("test")
	s.ctx.Bus = bus
	var got []authn.SessionsRevokedEvent
	service.Subscribe(bus, func(ev authn.SessionsRevokedEvent) { got = append(got, ev) })

	opCtx := testOpCtx("1.1.1.1")
	reg, _ := s.handleRegister(opCtx, &AuthRegisterRequest{Username: "mae", Password: "hunter22"})
	resolved, err := s.Resolve(context.Background(), reg.SessionToken, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(resolved.SessionID, HashToken(reg.SessionToken)) {
		t.Fatal("Resolve's SessionID is not the session's token hash")
	}

	WithSessionToken(opCtx, reg.SessionToken)
	if err := s.handleLogout(opCtx, &AuthLogoutRequest{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UserID != reg.UserID || !bytes.Equal(got[0].SessionID, resolved.SessionID) {
		t.Fatalf("logout published %+v, want user %s session %x", got, reg.UserID, resolved.SessionID)
	}

	login, _ := s.handleLogin(opCtx, &AuthLoginRequest{Username: "mae", Password: "hunter22"})
	WithSessionToken(opCtx, login.SessionToken)
	rotated, _, err := s.handleChangePassword(opCtx, &AuthChangePasswordRequest{
		CurrentPassword: "hunter22", NewPassword: "newer-than-eight",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("change-password published %d events, want 1", len(got)-1)
	}
	ev := got[1]
	if ev.UserID != reg.UserID || len(ev.SessionID) != 0 || !bytes.Equal(ev.KeepSessionID, HashToken(rotated)) {
		t.Fatalf("change-password published %+v, want every session of %s but the rotated one", ev, reg.UserID)
	}
	if !ev.Covers(reg.UserID, HashToken(login.SessionToken)) {
		t.Error("the change does not cover the session that made it")
	}
	for _, e := range got {
		for _, b := range [][]byte{e.SessionID, e.KeepSessionID} {
			if bytes.Contains(b, []byte(reg.SessionToken)) || bytes.Contains(b, []byte(rotated)) {
				t.Errorf("event %+v carries a token", e)
			}
		}
	}
}
