package net

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The op-channel's per-IP auth rate limit and audit read the address
// HandleWebSocket records. Behind a trusted proxy it must be the client the
// proxy forwarded for (the rightmost untrusted X-Forwarded-For hop), not the
// proxy and not the client-written leftmost hop; from an untrusted peer the
// header is ignored.
func TestHandleWebSocket_ClientIPBehindTrustedProxy(t *testing.T) {
	cases := []struct {
		name    string
		trusted []netip.Prefix
		want    string
	}{
		{"loopback peer trusted", []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, "198.51.100.7"},
		{"peer not trusted", []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, "127.0.0.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cm := NewConnManager()
			cm.TrustedProxies = tc.trusted
			got := make(chan string, 1)
			cm.OnUpgrade = func(u UpgradeContext) { got <- cm.RemoteAddrString(u.ConnID) }
			srv := httptest.NewServer(http.HandlerFunc(cm.HandleWebSocket))
			defer srv.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), &websocket.DialOptions{
				HTTPHeader: http.Header{"X-Forwarded-For": []string{"6.6.6.6, 198.51.100.7"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close(websocket.StatusNormalClosure, "")
			select {
			case addr := <-got:
				ip, _ := netip.ParseAddrPort(addr)
				if addr != tc.want && ip.Addr().String() != tc.want {
					t.Errorf("RemoteAddrString = %q, want client %s", addr, tc.want)
				}
			case <-ctx.Done():
				t.Fatal("OnUpgrade never ran")
			}
		})
	}
}
