package facadetest

import (
	"reflect"
	"testing"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/pkg/services/auth"
	"github.com/mmokit/mmokit/pkg/services/auth/authtest"
	"github.com/mmokit/mmokit/pkg/universe"
)

// TestRegisterAuthServiceWithMock registers auth against an in-memory
// repository (no Build, so no Postgres) and checks that it puts nothing on the
// client op channel: clients authenticate over HTTPS only (MOD-1.2).
func TestRegisterAuthServiceWithMock(t *testing.T) {
	p := universe.New(universe.Config{Mode: "all"})
	if err := mmokit.RegisterAuthServiceWithMock(p, authtest.NewMock()); err != nil {
		t.Fatalf("RegisterAuthServiceWithMock: %v", err)
	}
	authPkg := reflect.TypeFor[auth.AuthLoginRequest]().PkgPath()
	for _, e := range p.Wire().TypedOps() {
		if e.RequestType.PkgPath() == authPkg {
			t.Errorf("RegisterAuthService registered op %s: auth is HTTPS only", e.RequestType)
		}
	}
}
