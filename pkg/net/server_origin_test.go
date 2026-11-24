package net

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// wsURLFromHTTP converts an httptest "http://127.0.0.1:port" base into a
// "ws://127.0.0.1:port" URL.
func wsURLFromHTTP(httpURL string) string {
	return "ws" + httpURL[len("http"):]
}

func TestHandleWebSocket_RejectsCrossOrigin(t *testing.T) {
	cm := NewConnManager()
	srv := httptest.NewServer(http.HandlerFunc(cm.HandleWebSocket))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://evil.example.com"}},
	})
	if err == nil {
		c.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected cross-origin WS dial to be rejected, got success")
	}
}

func TestHandleWebSocket_AllowsSameOrigin(t *testing.T) {
	cm := NewConnManager()
	srv := httptest.NewServer(http.HandlerFunc(cm.HandleWebSocket))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Origin host == request Host (both the httptest server's addr) -> same-origin.
	c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{srv.URL}},
	})
	if err != nil {
		t.Fatalf("expected same-origin WS dial to succeed: %v", err)
	}
	c.Close(websocket.StatusNormalClosure, "")
}

func TestHandleWebSocket_AllowsNoOriginHeader(t *testing.T) {
	// Native (non-browser) clients send no Origin header and must be allowed.
	cm := NewConnManager()
	srv := httptest.NewServer(http.HandlerFunc(cm.HandleWebSocket))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), nil)
	if err != nil {
		t.Fatalf("expected no-Origin WS dial to succeed: %v", err)
	}
	c.Close(websocket.StatusNormalClosure, "")
}

func TestHandleWebSocket_AllowsListedOrigin(t *testing.T) {
	cm := NewConnManager()
	cm.AllowedOrigins = []string{"trusted.example.com"}
	srv := httptest.NewServer(http.HandlerFunc(cm.HandleWebSocket))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://trusted.example.com"}},
	})
	if err != nil {
		t.Fatalf("expected allowlisted origin to succeed: %v", err)
	}
	c.Close(websocket.StatusNormalClosure, "")
}

func TestHandleWebSocket_AllowsSchemeQualifiedOrigin(t *testing.T) {
	// CORS-derived entries are full "scheme://host" origins; confirm such a
	// pattern matches the corresponding browser Origin. This is the exact
	// mechanism the simple example's cross-origin dev setup relies on (page on
	// :5174 served over http, WS endpoint on :8080).
	cm := NewConnManager()
	cm.AllowedOrigins = []string{"http://cross.example.com:5174"}
	srv := httptest.NewServer(http.HandlerFunc(cm.HandleWebSocket))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"http://cross.example.com:5174"}},
	})
	if err != nil {
		t.Fatalf("expected scheme-qualified allowlisted origin to succeed: %v", err)
	}
	c.Close(websocket.StatusNormalClosure, "")
}

// A game connection must outlive the listener's ReadTimeout and WriteTimeout
// (internal/httpserve): both are measured from the upgrade request, and a
// session lasts hours. After both have long expired the server must still
// read the client (the read pump would otherwise fail and unregister the
// connection) and still write to it.
func TestHandleWebSocket_SurvivesServerTimeouts(t *testing.T) {
	const timeout = 200 * time.Millisecond
	cm := NewConnManager()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(cm.HandleWebSocket))
	srv.Config.ReadTimeout = timeout
	srv.Config.WriteTimeout = timeout
	srv.Start()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURLFromHTTP(srv.URL), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()
	waitFor(t, "connection registered", func() bool { return cm.ConnectionCount() == 1 })
	ids := cm.ActiveConnIDs()

	time.Sleep(3 * timeout)
	if n := cm.ConnectionCount(); n != 1 {
		t.Fatalf("ConnectionCount = %d after the server timeouts, want 1", n)
	}
	if res := cm.Send(ids[0], []byte("late")); !res.Queued() {
		t.Fatalf("Send after the server timeouts: %+v", res)
	}
	_, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("client read after the server timeouts: %v", err)
	}
	if string(msg) != "late" {
		t.Fatalf("client read %q, want %q", msg, "late")
	}
}
