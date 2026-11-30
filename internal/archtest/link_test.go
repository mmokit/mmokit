package archtest

import (
	"os/exec"
	"strings"
	"testing"
)

// optionalLinkRoots are import-path trees a minimal game must not link
// (endstate §16, "Minimal games link nothing optional"): the PostgreSQL driver
// and migration runner, every optional module under ext/ (chat, auth,
// postgres, admin), and the old admin backend path, so it cannot come back in
// the core. A root matches itself and every package below it. Any one of them
// in examples/simple's dependency graph means the core reaches an optional
// module again, through the facade or through pkg/universe.
var optionalLinkRoots = []string{
	"github.com/jackc/pgx",
	"github.com/golang-migrate/migrate",
	"github.com/mmokit/mmokit/ext",
	"github.com/mmokit/mmokit/pkg/admin",
}

// TestSimpleLinksNoPgx fails when the smallest example's binary links pgx, the
// migration runner or any ext/ package. It reads the dependency graph the
// compiler would link (`go list -deps`), so an import added anywhere in the
// core shows up here without the test naming the package that added it.
func TestSimpleLinksNoPgx(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./examples/simple")
	cmd.Dir = moduleRoot(t)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("go list -deps ./examples/simple: %v\n%s", err, ee.Stderr)
		}
		t.Fatalf("go list -deps ./examples/simple: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps ./examples/simple printed nothing")
	}
	var bad []string
	for _, dep := range deps {
		for _, root := range optionalLinkRoots {
			if dep == root || strings.HasPrefix(dep, root+"/") {
				bad = append(bad, dep)
				break
			}
		}
	}
	if len(bad) > 0 {
		t.Errorf("examples/simple links %d optional package(s); the core must reach them only through seams a game wires in:\n  %s",
			len(bad), strings.Join(bad, "\n  "))
	}
}
