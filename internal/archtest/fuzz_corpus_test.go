package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fuzzTarget is one `func FuzzX(f *testing.F)` declared in a _test.go file.
type fuzzTarget struct {
	name string
	pkg  string // module-relative package directory, slash-separated
}

// TestEveryFuzzTargetHasASeedCorpus holds every fuzz target in the module to
// the contract `just fuzz-corpus` and the nightly fuzz job rely on:
//
//   - its package declares TestFuzzSeedCorpus, and that test names the target,
//     so the committed seeds are asserted byte-for-byte against a builder;
//   - its package's testdata/fuzz/<Target>/ holds at least one committed seed;
//   - the `fuzz-corpus` recipe regenerates its package;
//   - the `fuzz` recipe, which nightly.yml's blocking fuzz job runs, mutates it.
//
// The per-package TestFuzzSeedCorpus checks the bytes; this test checks that
// no target is missing from that arrangement. A new target anywhere in the
// module fails here until it has a builder, a corpus and a place in both
// recipes.
func TestEveryFuzzTargetHasASeedCorpus(t *testing.T) {
	root := moduleRoot(t)
	targets, corpusTests := findFuzzTargets(t, root)
	if len(targets) == 0 {
		t.Fatal("found no fuzz targets; the walk is broken")
	}

	justfile, err := os.ReadFile(filepath.Join(root, "justfile"))
	if err != nil {
		t.Fatal(err)
	}
	corpusPkgs := fuzzCorpusRecipePackages(t, string(justfile))

	for _, target := range targets {
		where := target.pkg + "." + target.name

		named, ok := corpusTests[target.pkg]
		switch {
		case !ok:
			t.Errorf("%s: package %s declares no TestFuzzSeedCorpus to assert its seeds against a builder", where, target.pkg)
		case !slices.Contains(named, target.name):
			t.Errorf("%s: %s/TestFuzzSeedCorpus never names %q, so no builder covers its seeds", where, target.pkg, target.name)
		}

		dir := filepath.Join(root, filepath.FromSlash(target.pkg), "testdata", "fuzz", target.name)
		entries, err := os.ReadDir(dir)
		if err != nil || !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Type().IsRegular() }) {
			t.Errorf("%s: no committed seed corpus in %s; add a builder and run `just fuzz-corpus`", where, dir)
		}

		if !slices.Contains(corpusPkgs, "./"+target.pkg) {
			t.Errorf("%s: the `fuzz-corpus` recipe does not regenerate ./%s", where, target.pkg)
		}

		run := regexp.MustCompile(`(?m)^\s+go test \./` + regexp.QuoteMeta(target.pkg) +
			` -run '\^\$' -fuzz ` + regexp.QuoteMeta(target.name) + ` -fuzztime `)
		if !run.Match(justfile) {
			t.Errorf("%s: the `fuzz` recipe does not mutate it, so the nightly fuzz job never runs it", where)
		}
	}
	t.Logf("checked %d fuzz targets", len(targets))
}

// findFuzzTargets returns every fuzz target in the module's _test.go files and,
// per package, the string literals inside its TestFuzzSeedCorpus.
func findFuzzTargets(t *testing.T, root string) ([]fuzzTarget, map[string][]string) {
	t.Helper()
	var targets []fuzzTarget
	corpusTests := map[string][]string{}
	fset := token.NewFileSet()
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
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			switch {
			case fn.Name.Name == "TestFuzzSeedCorpus":
				corpusTests[pkg] = append(corpusTests[pkg], stringLiterals(fn.Body)...)
			case strings.HasPrefix(fn.Name.Name, "Fuzz") && takesTestingF(fn):
				targets = append(targets, fuzzTarget{name: fn.Name.Name, pkg: pkg})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return targets, corpusTests
}

// takesTestingF reports whether fn has the fuzz-target signature
// func(*testing.F).
func takesTestingF(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "F" {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "testing"
}

func stringLiterals(n ast.Node) []string {
	var out []string
	ast.Inspect(n, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

// fuzzCorpusRecipePackages returns the package arguments of the `go test` line
// in the justfile's `fuzz-corpus` recipe.
func fuzzCorpusRecipePackages(t *testing.T, justfile string) []string {
	t.Helper()
	lines := strings.Split(justfile, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "fuzz-corpus:") {
			continue
		}
		var pkgs []string
		for _, body := range lines[i+1:] {
			if !strings.HasPrefix(body, "    ") {
				break
			}
			for _, field := range strings.Fields(body) {
				if strings.HasPrefix(field, "./") {
					pkgs = append(pkgs, field)
				}
			}
		}
		return pkgs
	}
	t.Fatal("justfile has no `fuzz-corpus` recipe")
	return nil
}
