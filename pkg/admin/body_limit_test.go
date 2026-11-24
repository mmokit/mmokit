package admin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mmokit/mmokit/pkg/cmdsys"
)

type countingBody struct {
	r io.Reader
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type repeatByte byte

func (b repeatByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

// bigJSON is a valid JSON object with one string field of size bytes,
// generated lazily.
func bigJSON(field string, size int64) *countingBody {
	return &countingBody{r: io.MultiReader(
		strings.NewReader(`{"`+field+`":"`),
		io.LimitReader(repeatByte('a'), size),
		strings.NewReader(`"}`),
	)}
}

// Every admin handler that decodes a JSON body caps it: a body over the cap
// answers 413 and is read no further than the cap.
func TestAdminRejectsOversizedBody(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	type msgArgs struct {
		Msg string `json:"msg"`
	}
	s.registry = cmdsys.NewRegistry()
	if err := s.registry.Register(cmdsys.Command{
		Verb: "test.msg", Capability: "test.msg", Args: msgArgs{}, Route: cmdsys.RouteLocal,
		Handler: func(context.Context, *cmdsys.Env, any) (any, error) { return nil, nil },
	}); err != nil {
		t.Fatal(err)
	}
	s.dispatcher = cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: s.registry})
	admin := cmdsys.Caller{ID: "josh", Source: cmdsys.SourceAdminHTTP, Grants: []cmdsys.Grant{{Pattern: "*.*", Allow: true}}}

	for _, tc := range []struct {
		name    string
		path    string
		field   string
		limit   int64
		handler http.HandlerFunc
	}{
		{"login", "/admin/api/auth/login", "username", maxSmallBodyBytes, s.handleLogin},
		{"log toggle", "/admin/api/logs/categories/admin", "enabled", maxSmallBodyBytes, s.handleLogToggle},
		{"command", "/admin/api/commands/test.msg", "msg", maxCommandBodyBytes, s.handleCommandInvoke},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := bigJSON(tc.field, 8<<20)
			r := httptest.NewRequest(http.MethodPost, tc.path, body)
			r = r.WithContext(context.WithValue(r.Context(), ctxKeyCaller, admin))
			w := httptest.NewRecorder()
			tc.handler(w, r)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("status: got %d, want 413; body=%s", w.Code, w.Body.String())
			}
			if body.n > tc.limit+1 {
				t.Errorf("handler read %d body bytes, want at most %d", body.n, tc.limit+1)
			}
		})
	}

	// A command body between the small cap and the command cap is accepted:
	// the command cap, not the small one, governs verb arguments.
	body := bigJSON("msg", maxSmallBodyBytes*4)
	r := httptest.NewRequest(http.MethodPost, "/admin/api/commands/test.msg", body)
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyCaller, admin))
	w := httptest.NewRecorder()
	s.handleCommandInvoke(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("a %d-byte command body: status %d, body=%s", body.n, w.Code, w.Body.String())
	}
}
