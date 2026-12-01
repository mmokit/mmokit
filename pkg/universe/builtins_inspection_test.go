// Package universe — builtins_inspection_test.go
//
// Covers the cluster / gateway / session inspection verbs plus the new
// --live fan-out + --json adapter rendering. Uses newCmdsysTestCoord
// which spins up a colocated fixture for single-host tests and a
// distributed fixture (real gRPC MeshControl) for multi-host tests.
// Multi-host inspection verbs exercise the live fan-out path end-to-end.

package universe

import (
	"strings"
	"testing"
)

// seedGateway registers a live in-process gateway in the coord's gateway
// registry, allocating it first if the coord was built without the control
// plane.
func seedGateway(coord *Process, id, grpcAddr string) {
	if coord.gatewayRegistry == nil {
		coord.gatewayRegistry = NewGatewayRegistry(coord.Log)
	}
	coord.gatewayRegistry.Register(id, "", grpcAddr, true)
	coord.gatewayRegistry.Touch(id)
}

// wireInspectionBuiltins is a no-op — builtins are now registered
// automatically by New.registerAllBuiltins(). Kept as a
// named function so test call sites compile without a diff.
func wireInspectionBuiltins(t *testing.T, coord *Process) {
	t.Helper()
}

// seedSession writes a route into sessionRoutes and marks the player active
// on the coord so ActiveUserHost + c.players reflect the state.
func seedSession(coord *Process, gwID string, connID uint32, username, hostID, cellID string) {
	coord.sessionRoutes.Set(&SessionRoute{
		Key:      SessionKey{GatewayID: gwID, ConnID: connID},
		Username: username,
		HostID:   hostID,
		CellID:   MeshCellID(cellID),
		Epoch:    1,
	})
	coord.notifySessionActive(username, hostID, MeshCellID(cellID))
}

// ── gateway.list ──────────────────────────────────────────────────────────────

// TestGatewayList_OnlyInprocGateway: with no other gateway, gateway.list shows
// the coordinator's own, which registered over in-memory MeshControl
// (MOD-2.5b) and is marked "*".
func TestGatewayList_OnlyInprocGateway(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "gateway.list", gatewayListArgs{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if len(res.PerTarget) != 1 || !res.PerTarget[0].OK {
		t.Fatalf("bad result: %+v", res)
	}
	rows := res.PerTarget[0].Result.(gatewayListResult).Gateways
	if len(rows) != 1 || rows[0].ID != coord.gateway.id || !strings.HasSuffix(rows[0].State, "*") {
		t.Errorf("rows = %+v, want only the in-process gateway %q, marked *", rows, coord.gateway.id)
	}
}

func TestGatewayList_WithSeededGateways(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	seedGateway(coord, "gw-a", "127.0.0.1:9101")
	seedGateway(coord, "gw-b", "127.0.0.1:9102")

	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "gateway.list", gatewayListArgs{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	rows := res.PerTarget[0].Result.(gatewayListResult).Gateways
	if len(rows) != 3 {
		t.Fatalf("expected 2 seeded gateways and the in-process one, got %d", len(rows))
	}
	byID := map[string]GatewayRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	if byID["gw-a"].GRPCAddr != "127.0.0.1:9101" {
		t.Errorf("gw-a GRPCAddr = %q, want 127.0.0.1:9101", byID["gw-a"].GRPCAddr)
	}
	if !strings.Contains(byID["gw-a"].State, "Live") {
		t.Errorf("gw-a state = %q, want contains Live", byID["gw-a"].State)
	}
}

// ── gateway.info ──────────────────────────────────────────────────────────────

func TestGatewayInfo_UnknownReturnsError(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	// Must allocate the registry even though we're not seeding — gateway.info
	// short-circuits on nil registry.
	if coord.gatewayRegistry == nil {
		coord.gatewayRegistry = NewGatewayRegistry(coord.Log)
	}
	res, _ := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "gateway.info", gatewayInfoArgs{ID: "missing"})
	if res.PerTarget[0].OK {
		t.Fatal("expected error, got OK")
	}
}

func TestGatewayInfo_WithSessions(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	seedGateway(coord, "gw-a", "127.0.0.1:9101")
	key := SessionKey{GatewayID: "gw-a", ConnID: 42}
	coord.gatewayRegistry.AddSession("gw-a", key)
	seedSession(coord, "gw-a", 42, "alice", "host-a", "cell_0_0")

	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "gateway.info", gatewayInfoArgs{ID: "gw-a"})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	info := res.PerTarget[0].Result.(gatewayInfoResult)
	if info.ID != "gw-a" {
		t.Errorf("ID = %q", info.ID)
	}
	if info.SessionCount != 1 {
		t.Errorf("SessionCount = %d, want 1", info.SessionCount)
	}
}

// ── session.list / session.info ──────────────────────────────────────────────

func TestSessionList_Populated(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	seedSession(coord, "gw-a", 1, "alice", "host-a", "cell_0_0")
	seedSession(coord, "gw-a", 2, "bob", "host-a", "cell_1_0")

	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "session.list", sessionListArgs{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	rows := res.PerTarget[0].Result.(sessionListResult).Sessions
	if len(rows) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(rows))
	}
	// Sorted by (gateway, connID).
	if rows[0].ConnID != 1 || rows[1].ConnID != 2 {
		t.Errorf("ordering: got %d,%d", rows[0].ConnID, rows[1].ConnID)
	}
	if rows[0].Username != "alice" || rows[1].Username != "bob" {
		t.Errorf("usernames: got %q,%q", rows[0].Username, rows[1].Username)
	}
}

func TestSessionInfo_HappyAndMissing(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	seedSession(coord, "gw-a", 42, "xennion", "host-a", "cell_0_0")

	// Happy path.
	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "session.info", sessionInfoArgs{Key: "gw-a:42"})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	info := res.PerTarget[0].Result.(sessionInfoResult)
	if info.Username != "xennion" || info.Host != "host-a" || info.Cell != "cell_0_0" {
		t.Errorf("unexpected session: %+v", info)
	}
	if !info.Online {
		t.Errorf("Online = false, want true (seedSession calls notifySessionActive)")
	}

	// Missing key.
	res2, _ := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "session.info", sessionInfoArgs{Key: "gw-a:99"})
	if res2.PerTarget[0].OK {
		t.Fatal("expected error for unknown session")
	}

	// Malformed key.
	res3, _ := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "session.info", sessionInfoArgs{Key: "malformed"})
	if res3.PerTarget[0].OK {
		t.Fatal("expected parse error for malformed key")
	}
}

// ── cluster.overview ─────────────────────────────────────────────────────────

func TestClusterOverview_Rendering(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a", "host-b"})
	wireInspectionBuiltins(t, coord)
	seedGateway(coord, "gw-a", "127.0.0.1:9101")
	seedSession(coord, "gw-a", 1, "alice", "host-a", "cell_0_0")

	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "cluster.overview", clusterOverviewArgs{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	out := res.PerTarget[0].Result.(clusterOverviewResult).Output
	mustContain := []string{"host-a", "host-b", "gw-a", "hosts:", "gateways:", "cell distribution:"}
	for _, s := range mustContain {
		if !strings.Contains(out, s) {
			t.Errorf("overview missing %q; output was:\n%s", s, out)
		}
	}
}

// ── cell.snapshot (internal fan-out verb) ────────────────────────────────────

func TestCellSnapshot_MultiHost(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a", "host-b"})
	wireInspectionBuiltins(t, coord)

	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "cell.snapshot", cellSnapshotArgs{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	// Two hosts → two PerTarget entries. Multi-target result is expected.
	if len(res.PerTarget) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(res.PerTarget))
	}
	for _, tr := range res.PerTarget {
		if !tr.OK {
			t.Errorf("target %s failed: %s", tr.TargetID, tr.Error)
		}
	}
}

// ── cell.list (fan-out consumer) ─────────────────────────────────────────────

// cell.list always fans out cell.snapshot via RouteAllHosts to merge fresh
// per-host metrics into the coord-side ownership view. Two back-to-back
// invocations should report the same cell set.
func TestCellList_FanOutMerges(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a", "host-b"})
	wireInspectionBuiltins(t, coord)

	first, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "cell.list", cellListArgs{})
	if err != nil {
		t.Fatalf("invoke first: %v", err)
	}
	firstRows := first.PerTarget[0].Result.(cellListResult).Cells
	if len(firstRows) == 0 {
		t.Fatal("expected at least one cell row")
	}

	second, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "cell.list", cellListArgs{})
	if err != nil {
		t.Fatalf("invoke second: %v", err)
	}
	secondRows := second.PerTarget[0].Result.(cellListResult).Cells
	if len(secondRows) != len(firstRows) {
		t.Errorf("first=%d rows, second=%d rows (should match)", len(firstRows), len(secondRows))
	}
}

// ── gateway.list --json path (adapter level) ─────────────────────────────────

// Adapter-level --json handling is covered at the engine level; we validate
// here that gateway.list itself produces a sensible JSON-marshalable result
// (no unexported fields that would lose data in marshaling).

func TestGatewayList_JSONShape(t *testing.T) {
	coord := newCmdsysTestCoord(t, []string{"host-a"})
	wireInspectionBuiltins(t, coord)
	seedGateway(coord, "gw-a", "127.0.0.1:9101")

	res, err := coord.CmdDispatcher().Invoke(cmdCtx(t), opCaller(), "gateway.list", gatewayListArgs{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	// Every public field is exported capital-first, so json.Marshal of Result
	// round-trips every piece of data. Smoke-check by asserting the rendered
	// row has non-empty derived columns.
	rows := res.PerTarget[0].Result.(gatewayListResult).Gateways
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	for _, r := range rows {
		if r.HeartbeatAge == "" {
			t.Errorf("%s: HeartbeatAge empty — expected a duration", r.ID)
		}
	}
}
