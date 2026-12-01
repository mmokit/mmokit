package facadetest

import (
	"testing"

	"github.com/mmokit/mmokit"
)

// newFacadeProcess builds the headless single-cell Process the registry tests
// register against. The wire registries hang off a Process now, so a test that
// exercises a registration verb needs one.
func newFacadeProcess(t *testing.T) *mmokit.Process {
	t.Helper()
	return mmokit.New(mmokit.Config{
		Mode:     "all",
		CellsX:   1,
		CellsY:   1,
		Headless: true,
	})
}

// cellsOnlyMode is the role set for tests that stand a transport on a cell's
// engine ConnMgr in for a client: without a gateway the cells send to the
// process's ConnManager directly. In the all preset they send through the
// local host's VirtualConnManager to the embedded gateway (MOD-2.5a), so the
// engine ConnMgr is not the ConnManager there.
const cellsOnlyMode = "coordinator,host"
