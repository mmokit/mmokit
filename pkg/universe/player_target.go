package universe

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/engine"
)

// PlayerTarget is the result of ResolvePlayerTarget. Exactly one of Online
// or Offline is non-nil when the player exists; both are nil when the
// player is unknown to this process.
type PlayerTarget struct {
	Username  string
	Stage     *Stage // non-nil iff Online != nil
	Online    *engine.PlayerSession
	Offline   PlayerDataAccessor // non-nil iff persisted state was found here
	DirtyMark func()             // call after mutating Offline (no-op when Online or NotFound)
}

// PlayerDataAccessor is the minimal surface ResolvePlayerTarget exposes
// for offline players. The game's persisted PlayerData satisfies it via
// a thin accessor shim. Universe stays game-agnostic — the game installs
// an implementation via Process.SetPlayerDataLocator.
type PlayerDataAccessor interface {
	GetUsername() string
	GetCellX() int32
	GetCellY() int32
	GetX() float32
	GetY() float32
	SetCell(cellX, cellY int32)
	SetPosition(x, y float32)
}

// PlayerDataLocator is the universe-side hook that game code installs at
// startup. universe never reaches into a concrete PlayerRepo — it only
// uses this interface, which the game's repo adapts to.
//
// Get returns the persisted accessor for username plus a DirtyMark
// closure to call after mutating it. Returning (nil, _, true) is treated
// identically to (_, _, false) — the caller falls through to NotFound.
//
// ListOffline returns every persisted player accessible to this locator.
// Used by the player.list --all internal fan-out (player.list_offline).
// Implementations may return a snapshot; callers must not mutate entries
// without calling the corresponding DirtyMark from Get.
type PlayerDataLocator interface {
	Get(username string) (PlayerDataAccessor, func(), bool)
	ListOffline() []PlayerDataAccessor
}

// ResolvePlayerTarget looks up the named user across local cells (online
// branch) and falls back to the registered PlayerDataLocator (offline
// branch). Returns a NotFound zero-value PlayerTarget when neither
// branch hits. DirtyMark is always non-nil — a no-op closure when there
// is nothing to mark dirty.
//
// The online branch reads each cell's player registry on that cell's loop
// (findPlayerSession), so it waits behind a busy loop for at most
// playerLookupTimeout per cell. It returns an error, and no target, when a
// running cell did not answer: the player may be online there, and falling
// through to the offline branch would edit a persisted copy the live
// session later overwrites. Use Online only inside a job on Stage's loop.
func ResolvePlayerTarget(ctx context.Context, env *cmdsys.Env, username string) (PlayerTarget, error) {
	username = strings.ToLower(username)
	t := PlayerTarget{Username: username, DirtyMark: func() {}}
	if env == nil || env.Local == nil || env.Local.Process == nil {
		return t, nil
	}
	proc, ok := env.Local.Process.(*Process)
	if !ok {
		return t, nil
	}
	cell, sess, err := findPlayerSession(ctx, proc, username)
	if err != nil {
		return t, err
	}
	if sess != nil {
		t.Stage = cell.Stage
		t.Online = sess
		return t, nil
	}
	proc.mu.RLock()
	loc := proc.playerDataLocator
	proc.mu.RUnlock()
	if loc != nil {
		if data, mark, ok := loc.Get(username); ok && data != nil {
			t.Offline = data
			if mark != nil {
				t.DirtyMark = mark
			}
			return t, nil
		}
	}
	return t, nil
}

// playerLookupTimeout bounds the wait on one cell's loop during a player
// lookup, as netIDLookupTimeout does for entity owners.
const playerLookupTimeout = netIDLookupTimeout

// findPlayerSession returns the cell holding username's live session and
// that session, or (nil, nil, nil) when no local cell has one. PlayerManager
// is loop-owned, so each cell's registry is read in a job on its own loop,
// as findCellOwningNetID reads the NetID index. A stopped cell holds no
// player and is skipped; a running cell that does not answer in time makes
// the lookup fail rather than report the player absent.
func findPlayerSession(ctx context.Context, coord *Process, username string) (*Cell, *engine.PlayerSession, error) {
	var unreached []error
	for _, c := range coord.CellsSnapshot() {
		if c == nil || c.Engine == nil || c.Engine.Players == nil || c.Stage == nil {
			continue
		}
		players := c.Engine.Players
		cellCtx, cancel := context.WithTimeout(ctx, playerLookupTimeout)
		sess, err := runOnCell(cellCtx, c, func() (*engine.PlayerSession, error) {
			return players.ByUsername(username), nil
		})
		cancel()
		switch {
		case errors.Is(err, engine.ErrLoopStopped):
			logPlayerLookup(coord, "player %q lookup: skipped %s: loop stopped (cell retired)", username, c.MeshID())
		case err != nil:
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, nil, fmt.Errorf("player %q lookup: %w", username, ctxErr)
			}
			logPlayerLookup(coord, "player %q lookup: %s did not answer: %v", username, c.MeshID(), err)
			unreached = append(unreached, fmt.Errorf("cell %s: %w", c.MeshID(), err))
		case sess != nil:
			return c, sess, nil
		}
	}
	if len(unreached) > 0 {
		return nil, nil, fmt.Errorf("player %q lookup: %w", username, errors.Join(unreached...))
	}
	return nil, nil, nil
}

// logPlayerLookup logs a player-lookup event under CatMeshCell, like
// logEntityLookup: every case it reports is a cell stopping or stalling.
func logPlayerLookup(coord *Process, format string, args ...any) {
	if coord.Log != nil {
		coord.Log.Log(CatMeshCell, "player commands: "+format, args...)
	}
}

// SetPlayerDataLocator installs the offline-player lookup hook. Called
// by game bootstrap after PlayerRepo is constructed (typically from
// cmd/server/main.go). Idempotent; subsequent calls replace the hook.
// nil is allowed (disables offline lookups).
func (c *Process) SetPlayerDataLocator(loc PlayerDataLocator) {
	c.mu.Lock()
	c.playerDataLocator = loc
	c.mu.Unlock()
}
