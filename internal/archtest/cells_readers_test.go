package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// guardedFields maps each field name whose readers are confined to one file
// to that file, relative to the module root. The process's local cell maps
// belong to the cell registry (MOD-2.6b): every other reader goes through its
// methods, which state the lock they need. The topology ownership map and the
// published topology belong to the control plane (MOD-2.6a), whose
// publishTopologyLocked is the one writer under Control.mu.
var guardedFields = map[string]string{
	"cells":         "pkg/universe/cell_registry.go",
	"cellOwner":     "pkg/universe/cell_registry.go",
	"cellToHostMap": "pkg/universe/control_plane.go",
	"topo":          "pkg/universe/control_plane.go",
}

// TestNoDirectCellsReaders fails for any non-test Go file in the module that
// names a guarded field outside the file that owns it, whatever the receiver:
// a selector (x.cells, x.cells[k], a method value x.topo.Load) or a key in a
// composite literal (Process{cells: ...}). The check is syntactic, so a field
// of an unrelated type with a guarded name is rejected too; pick another name.
func TestNoDirectCellsReaders(t *testing.T) {
	root := moduleRoot(t)
	files := 0
	owned := map[string]int{}
	var violations []string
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
		rel = filepath.ToSlash(rel)
		sites, err := findGuardedFieldUses(rel, src)
		if err != nil {
			return err
		}
		files++
		for _, s := range sites {
			if guardedFields[s.field] == rel {
				owned[s.field]++
				continue
			}
			violations = append(violations, s.String())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	// Each owning file must itself use its fields, or a rename (or a walk
	// that silently skips pkg/universe) would let the test pass vacuously.
	for field, file := range guardedFields {
		if owned[field] == 0 {
			t.Errorf("%s never names .%s: the walk or the guarded-field table is stale", file, field)
		}
	}
	slices.Sort(violations)
	for _, v := range violations {
		t.Error(v)
	}
	t.Logf("checked %d files; owners name the guarded fields %v times", files, owned)
}

// TestFindGuardedFieldUses pins the detector, so a refactor of it cannot turn
// TestNoDirectCellsReaders into a test that finds nothing.
func TestFindGuardedFieldUses(t *testing.T) {
	const src = `package p

type registry struct{ cells map[string]int }

func use(r *registry, p struct{ topo int }) {
	_ = r.cells["a"]
	for range r.cells {
	}
	f := r.cellOwner.Get
	_ = f
	_ = &registry{cells: nil}
	_ = p.topo
	_ = map[string]int{"cellToHostMap": 1}
	cells := 1
	_ = cells
}
`
	got, err := findGuardedFieldUses("p.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var have []string
	for _, s := range got {
		have = append(have, s.String())
	}
	want := []string{
		"p.go:6:8: .cells",
		"p.go:7:14: .cells",
		"p.go:9:9: .cellOwner",
		"p.go:11:16: .cells",
		"p.go:12:8: .topo",
	}
	if !slices.Equal(have, want) {
		t.Errorf("found\n  %s\nwant\n  %s", strings.Join(have, "\n  "), strings.Join(want, "\n  "))
	}
}

type fieldSite struct {
	pos   token.Position
	field string
}

func (s fieldSite) String() string { return s.pos.String() + ": ." + s.field }

// findGuardedFieldUses returns every selector whose selected name is a
// guarded field, and every composite-literal key naming one. A bare
// identifier is a local variable, not a field, and is not reported.
func findGuardedFieldUses(filename string, src []byte) ([]fieldSite, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []fieldSite
	report := func(id *ast.Ident) {
		if _, ok := guardedFields[id.Name]; ok {
			out = append(out, fieldSite{pos: fset.Position(id.Pos()), field: id.Name})
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			report(x.Sel)
		case *ast.CompositeLit:
			for _, el := range x.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok {
						report(k)
					}
				}
			}
		}
		return true
	})
	return out, nil
}
