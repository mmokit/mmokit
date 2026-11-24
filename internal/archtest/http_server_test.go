package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// requiredServerTimeouts are the http.Server fields every server in the module
// must set. A zero value in any of them means "no limit": ReadHeaderTimeout
// and ReadTimeout bound a slow client holding a connection open while it
// trickles a request, WriteTimeout bounds a client that never reads its
// response, and IdleTimeout bounds a kept-alive connection doing nothing.
// Long-lived handlers (WebSocket, SSE) lift the write deadline for their own
// response; see internal/httpserve.
var requiredServerTimeouts = []string{"ReadHeaderTimeout", "ReadTimeout", "WriteTimeout", "IdleTimeout"}

// TestEveryHTTPServerHasTimeouts fails for any http.Server constructed in a
// non-test Go file of this module without all four timeouts, whether as a
// composite literal (`http.Server{...}`, `&http.Server{...}`) or as
// `new(http.Server)`, which cannot set them at construction at all.
func TestEveryHTTPServerHasTimeouts(t *testing.T) {
	root := moduleRoot(t)
	files := 0
	var servers []serverSite
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		found, err := findHTTPServers(rel, src)
		if err != nil {
			return err
		}
		files++
		servers = append(servers, found...)
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	// A walk that silently found nothing would pass vacuously. The module has
	// had at least one production server since its first release.
	if files == 0 || len(servers) == 0 {
		t.Fatalf("walked %d Go files and found %d http.Server sites; the walk is broken", files, len(servers))
	}
	for _, s := range servers {
		if len(s.missing) > 0 {
			t.Errorf("%s: http.Server without %s", s.pos, strings.Join(s.missing, ", "))
		}
	}
	t.Logf("checked %d http.Server sites in %d files", len(servers), files)
}

// TestFindHTTPServers pins the detector itself, so a refactor of it cannot
// turn TestEveryHTTPServerHasTimeouts into a test that finds nothing.
func TestFindHTTPServers(t *testing.T) {
	const src = `package p

import (
	stdhttp "net/http"
	"time"
)

var full = &stdhttp.Server{
	ReadHeaderTimeout: time.Second,
	ReadTimeout:       time.Second,
	WriteTimeout:      time.Second,
	IdleTimeout:       time.Second,
}

var partial = stdhttp.Server{Addr: ":1", ReadHeaderTimeout: time.Second}

var bare = new(stdhttp.Server)

// Not net/http: a local type that happens to be called Server.
type Server struct{ Addr string }

var local = Server{Addr: ":2"}
`
	got, err := findHTTPServers("p.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"p.go:8:13":  nil,
		"p.go:15:15": {"ReadTimeout", "WriteTimeout", "IdleTimeout"},
		"p.go:17:12": requiredServerTimeouts,
	}
	if len(got) != len(want) {
		t.Fatalf("found %d sites, want %d: %+v", len(got), len(want), got)
	}
	for _, s := range got {
		w, ok := want[s.pos]
		if !ok {
			t.Errorf("unexpected site %s", s.pos)
			continue
		}
		if !slices.Equal(s.missing, w) {
			t.Errorf("%s: missing %v, want %v", s.pos, s.missing, w)
		}
	}
}

type serverSite struct {
	pos     string
	missing []string
}

// findHTTPServers returns every http.Server construction in one file, with
// the required timeout fields it does not set. It resolves the file's own
// name for net/http, so an aliased or dot import is still caught.
func findHTTPServers(filename string, src []byte) ([]serverSite, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	httpName := ""
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if p != "net/http" {
			continue
		}
		httpName = "http"
		if imp.Name != nil {
			httpName = imp.Name.Name
		}
	}
	if httpName == "" || httpName == "_" {
		return nil, nil
	}
	isServer := func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			return ok && id.Name == httpName && x.Sel.Name == "Server"
		case *ast.Ident:
			return httpName == "." && x.Name == "Server"
		}
		return false
	}

	var out []serverSite
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if x.Type == nil || !isServer(x.Type) {
				return true
			}
			set := map[string]bool{}
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok {
						set[k.Name] = true
					}
				}
			}
			var missing []string
			for _, field := range requiredServerTimeouts {
				if !set[field] {
					missing = append(missing, field)
				}
			}
			out = append(out, serverSite{pos: fset.Position(x.Pos()).String(), missing: missing})
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 && isServer(x.Args[0]) {
				out = append(out, serverSite{pos: fset.Position(x.Pos()).String(), missing: requiredServerTimeouts})
			}
		}
		return true
	})
	return out, nil
}

// skipDir reports whether a directory holds no Go the module builds: VCS and
// tool state, JavaScript dependency trees, fixtures, documentation, and
// directories the go tool itself ignores (leading "." or "_").
func skipDir(path, name string) bool {
	switch name {
	case "node_modules", "vendor", "testdata", "docs":
		return true
	}
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	// A nested module is not part of this one.
	_, err := os.Stat(filepath.Join(path, "go.mod"))
	return err == nil
}

// moduleRoot walks up from the test's working directory to the go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}
