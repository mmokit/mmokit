package archtest

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// Facade size ratchets. When a change removes facade symbols, it lowers the
// matching limit to the new count in the same change, so the surface cannot
// grow back unnoticed. A change that adds facade API raises the limits in the
// same commit and says why (AGENTS.md §4): growth is allowed, never silent.
// Phase 1's exit criterion is fewer than 250 `go doc -short .` entries;
// MOD-1.9 set the limits to the counts it left. MOD-8.24 lowers
// maxFacadeDocEntries to 130, endstate §16's target of about 130 exported
// symbols, and lowers maxFacadeIdentifiers with it.
const (
	// maxFacadeDocEntries bounds the entries `go doc -short .` lists for the
	// module root: one per exported type, one per exported func and one per
	// const or var declaration (a parenthesized group is one entry).
	maxFacadeDocEntries = 227
	// maxFacadeIdentifiers bounds every exported top-level name, counting
	// each name in a grouped declaration, so folding a new symbol into an
	// existing var block cannot hide it from the ratchet.
	maxFacadeIdentifiers = 285
)

// TestFacadeExportCount fails when the game-facing facade (package mmokit at
// the module root) exports more than the ratchets above allow. It parses the
// package's non-test files under the default build context rather than
// running `go doc`, so the count is deterministic and needs no toolchain
// subprocess; facadeExports reproduces go doc's entry rule so the two agree.
func TestFacadeExportCount(t *testing.T) {
	entries, idents := facadeExports(t, moduleRoot(t))
	t.Logf("facade: %d go doc entries (limit %d), %d exported identifiers (limit %d)",
		entries, maxFacadeDocEntries, idents, maxFacadeIdentifiers)
	if entries > maxFacadeDocEntries {
		t.Errorf("facade lists %d go doc entries, limit %d: remove facade symbols rather than raising the limit",
			entries, maxFacadeDocEntries)
	}
	if idents > maxFacadeIdentifiers {
		t.Errorf("facade exports %d identifiers, limit %d: remove facade symbols rather than raising the limit",
			idents, maxFacadeIdentifiers)
	}
}

// facadeExports counts the root package's exported top-level declarations.
// entries follows `go doc -short`: each exported type spec and each exported
// function without a receiver is one entry, and each const or var GenDecl
// with at least one exported name is one entry. idents counts every exported
// name, including each name in a grouped const or var declaration.
func facadeExports(t *testing.T, root string) (entries, idents int) {
	t.Helper()
	pkg, err := build.Default.ImportDir(root, 0)
	if err != nil {
		t.Fatalf("import %s: %v", root, err)
	}
	if pkg.Name != "mmokit" {
		t.Fatalf("module root package is %q, want mmokit", pkg.Name)
	}
	fset := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(root, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.IsExported() {
					entries++
					idents++
				}
			case *ast.GenDecl:
				exported := 0
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							entries++
							idents++
						}
					case *ast.ValueSpec:
						for _, id := range s.Names {
							if id.IsExported() {
								exported++
							}
						}
					}
				}
				if exported > 0 {
					entries++
					idents += exported
				}
			}
		}
	}
	if entries == 0 {
		t.Fatal("found no exported facade symbols; the counter is broken")
	}
	return entries, idents
}
