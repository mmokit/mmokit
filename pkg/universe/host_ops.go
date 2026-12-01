package universe

import (
	"context"
	"fmt"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// Coordinator-to-host cell operations. Split, merge and migrate commits
// release and rename cells on the host that runs them by sending CellRelease
// or CellRename on that host's MeshControl stream and waiting for its
// HostOpAck. Every host has such a stream, a host in the coordinator's own
// process included (it registers on the in-memory listener), so one path
// serves every mode (MOD-2.5c).

// releaseCell asks hostID to stop the cell it runs under cellKey and waits
// until the host has shut its loop down, or ctx expires. The host resolves
// the cell through its own cell map (releaseCellOnNode).
func (c *ControlPlane) releaseCell(ctx context.Context, hostID string, cellKey MeshCellID) error {
	return c.hostOp(ctx, hostID, "CellRelease "+string(cellKey), func(reqID uint64) *meshpb.CoordMessage {
		return &meshpb.CoordMessage{
			CoordEpoch: c.coordEpoch(),
			Msg: &meshpb.CoordMessage_CellRelease{
				CellRelease: &meshpb.CellRelease{CellId: string(cellKey), ReqId: reqID},
			},
		}
	})
}

// renameCell asks hostID to rekey its cell from `from` to `to` and waits
// until the rename is visible on the cell's game loop, or ctx expires. A
// merge commit renames the survivor sibling to the parent ID with it.
func (c *ControlPlane) renameCell(ctx context.Context, hostID string, from, to MeshCellID) error {
	return c.hostOp(ctx, hostID, "CellRename "+string(from)+"->"+string(to), func(reqID uint64) *meshpb.CoordMessage {
		return &meshpb.CoordMessage{
			CoordEpoch: c.coordEpoch(),
			Msg: &meshpb.CoordMessage_CellRename{
				CellRename: &meshpb.CellRename{FromCellId: string(from), ToCellId: string(to), ReqId: reqID},
			},
		}
	})
}

// hostOp sends the message build returns for a fresh request ID on hostID's
// control stream and blocks on the matching HostOpAck, which the control
// server's handleHostControl delivers through completePendingOp.
func (c *ControlPlane) hostOp(ctx context.Context, hostID, what string, build func(reqID uint64) *meshpb.CoordMessage) error {
	if c.controlServer == nil {
		return fmt.Errorf("host op %s on %s: no control server", what, hostID)
	}
	reqID := c.allocHostOpID()
	ch := c.registerPendingOp(reqID)
	if err := c.controlServer.sendCoordMessageToHost(hostID, build(reqID)); err != nil {
		c.cancelPendingOp(reqID, "dispatch failed")
		return fmt.Errorf("host op %s: dispatch to %s: %w", what, hostID, err)
	}
	select {
	case result := <-ch:
		if !result.ok {
			return fmt.Errorf("host op %s on %s failed: %s", what, hostID, result.error)
		}
		return nil
	case <-ctx.Done():
		c.cancelPendingOp(reqID, "ctx expired")
		return fmt.Errorf("host op %s on %s: %w", what, hostID, ctx.Err())
	}
}
