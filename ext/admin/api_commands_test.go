package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
)

func TestHandleCommandInvoke_Success(t *testing.T) {
	t.Parallel()
	reg := cmdsys.NewRegistry()
	type echoArgs struct {
		Msg string `json:"msg"`
	}
	type echoResult struct {
		Echo string `json:"echo"`
	}
	if err := reg.Register(cmdsys.Command{
		Verb:       "test.echo",
		Capability: "test.echo",
		Args:       echoArgs{},
		Result:     echoResult{},
		Route:      cmdsys.RouteLocal,
		Handler: func(_ context.Context, _ *cmdsys.Env, args any) (any, error) {
			a := args.(echoArgs)
			return echoResult{Echo: a.Msg}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	disp := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: reg})

	s := &Server{
		registry:   reg,
		dispatcher: disp,
		audit:      NewAuditLog(8),
		logger:     logger.New(),
	}

	body, _ := json.Marshal(map[string]string{"msg": "hi"})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/commands/test.echo", bytes.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyCaller, cmdsys.Caller{
		ID:     "josh",
		Source: cmdsys.SourceAdminHTTP,
		Grants: []cmdsys.Grant{{Pattern: "*.*", Allow: true}},
	}))
	w := httptest.NewRecorder()
	s.handleCommandInvoke(w, r)

	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		OK     bool `json:"ok"`
		Result struct {
			Echo string `json:"echo"`
		} `json:"result"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.Result.Echo != "hi" {
		t.Fatalf("echo=%q", resp.Result.Echo)
	}
}

// withCaller returns r carrying a caller that holds grants.
func withCaller(r *http.Request, grants ...string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ctxKeyCaller,
		cmdsys.Caller{ID: "op", Grants: parseGrants(grants)}))
}

// TestHandleCommandsList: the catalog lists only the verbs the caller's
// grants allow it to invoke.
func TestHandleCommandsList(t *testing.T) {
	t.Parallel()
	reg := cmdsys.NewRegistry()
	for _, v := range []string{"x.y", "z.w"} {
		_ = reg.Register(cmdsys.Command{
			Verb: v, Capability: cmdsys.Capability(v), Route: cmdsys.RouteLocal,
			Handler: func(context.Context, *cmdsys.Env, any) (any, error) { return nil, nil },
		})
	}
	s := &Server{registry: reg}
	for grant, want := range map[string]string{"x.*": "x.y", "*.*": "x.y,z.w", "cell.*": ""} {
		w := httptest.NewRecorder()
		s.handleCommandsList(w, withCaller(httptest.NewRequest(http.MethodGet, "/admin/api/commands", nil), grant))
		if w.Code != 200 {
			t.Fatalf("%s: status=%d", grant, w.Code)
		}
		var got []struct{ Verb string }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		verbs := make([]string, 0, len(got))
		for _, e := range got {
			verbs = append(verbs, e.Verb)
		}
		if joined := strings.Join(verbs, ","); joined != want {
			t.Errorf("grant %s: catalog %q, want %q", grant, joined, want)
		}
	}
}

// TestHandleCommandDescribe: a verb's schema is served with the grant that
// invokes it, and refused (403) without.
func TestHandleCommandDescribe(t *testing.T) {
	t.Parallel()
	reg := cmdsys.NewRegistry()
	type a struct{ X int }
	type b struct{ Y int }
	_ = reg.Register(cmdsys.Command{
		Verb: "x.y", Capability: "x.y", Args: a{}, Result: b{}, Route: cmdsys.RouteLocal,
		Handler: func(context.Context, *cmdsys.Env, any) (any, error) { return nil, nil },
	})
	s := &Server{registry: reg}
	for grant, want := range map[string]int{"x.y": 200, "x.*": 200, "cell.*": 403} {
		w := httptest.NewRecorder()
		s.handleCommandDescribe(w, withCaller(httptest.NewRequest(http.MethodGet, "/admin/api/commands/x.y", nil), grant))
		if w.Code != want {
			t.Fatalf("%s: status=%d body=%s, want %d", grant, w.Code, w.Body.String(), want)
		}
	}
}
