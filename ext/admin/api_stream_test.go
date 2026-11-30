package admin

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/admintopic"
)

// The admin listener sets ReadTimeout and WriteTimeout, and both are
// connection deadlines measured from the start of the request. An SSE stream
// outlives them by design, so handleStream must lift both for its own
// response: an expired write deadline fails every later event write, and an
// expired read deadline fails net/http's background read, which cancels the
// request context and ends the stream. Each case delivers an event well after
// both timeouts and requires it to arrive, over HTTP/1.1 and over HTTP/2 (the
// admin listener negotiates h2 whenever TLS is configured).
func TestAdminStreamSurvivesWriteTimeout(t *testing.T) {
	const timeout = 200 * time.Millisecond
	for _, tc := range []struct {
		name  string
		http2 bool
	}{
		{"http1", false},
		{"http2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bus := admintopic.NewTopicBus(0)
			defer bus.Close()
			store := NewMemorySessionStore()
			token, _, err := store.Create(SessionRecord{
				Username: "op", Grants: []string{"admin.stream.cells"}, ExpiresAt: time.Now().Add(time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			s := &Server{bus: bus, sessions: store}

			ts := httptest.NewUnstartedServer(s.requireSession(http.HandlerFunc(s.handleStream)))
			ts.Config.ReadTimeout = timeout
			ts.Config.WriteTimeout = timeout
			if tc.http2 {
				ts.EnableHTTP2 = true
				ts.StartTLS()
			} else {
				ts.Start()
			}
			defer ts.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/admin/api/stream?topics=cells", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("GET stream: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d", resp.StatusCode)
			}
			if wantMajor := map[bool]int{false: 1, true: 2}[tc.http2]; resp.ProtoMajor != wantMajor {
				t.Fatalf("negotiated %s, want HTTP/%d", resp.Proto, wantMajor)
			}

			// Outlive both server timeouts before the event exists.
			time.Sleep(3 * timeout)
			bus.Publish("cells", "after-timeout")

			got := make(chan string, 1)
			go func() {
				sc := bufio.NewScanner(resp.Body)
				for sc.Scan() {
					if line := sc.Text(); strings.HasPrefix(line, "data: ") {
						got <- line
						return
					}
				}
				got <- "stream ended: " + errString(sc.Err())
			}()
			select {
			case line := <-got:
				if line != `data: "after-timeout"` {
					t.Fatalf("got %q, want the event published after the timeouts", line)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no event within 3s of publishing; the stream died at the server timeout")
			}
		})
	}
}

func errString(err error) string {
	if err == nil {
		return "EOF"
	}
	return err.Error()
}
