package universe

import (
	"context"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/engine"
)

// TestPlayerLookupsRunOnLoop pins that the admin and debug-console player
// lookups read each cell's player registry on that cell's own loop goroutine.
// PlayerManager's maps are loop-owned and unguarded; before 2026-12-01 both
// ResolvePlayerTarget and the debug resolver read them from the command
// goroutine, which the race detector caught against processPendingSessions
// and RegisterPlayer (the evidence §7 hole #15 class MOD-0.17 fixed for
// NetIDs).
//
// The test makes that deterministic the way TestFindCellOwningNetID_RunsOnLoop
// does: it holds the loop inside a job that removes the session once
// released. An on-loop lookup queues behind it and then finds nobody; an
// off-loop one returns at once with a session the loop is about to drop.
func TestPlayerLookupsRunOnLoop(t *testing.T) {
	type outcome struct {
		online bool
		err    error
	}
	lookups := map[string]func(ctx context.Context, coord *Process) outcome{
		"ResolvePlayerTarget": func(ctx context.Context, coord *Process) outcome {
			env := &cmdsys.Env{Local: &cmdsys.LocalContext{Process: coord}}
			target, err := ResolvePlayerTarget(ctx, env, "alice")
			return outcome{online: target.Online != nil, err: err}
		},
		"debugResolver.UpdateSession": func(ctx context.Context, coord *Process) outcome {
			r := &processDebugResolver{coord: coord}
			found, err := r.UpdateSession(ctx, "alice", func(s *engine.PlayerSession) {
				s.DebugFlags |= engine.DebugTopology
			})
			return outcome{online: found, err: err}
		},
	}
	for name, lookup := range lookups {
		t.Run(name, func(t *testing.T) {
			coord := newTestCoordWithStage(t, "0_0", "host-a")
			cell := coord.CellByID("0_0")
			cell.Engine.Players.RegisterPlayer(7, "alice")

			gl := engine.NewGameLoop(cell.Engine, nil, nil, engine.Hooks{})
			loopCtx, stopLoop := context.WithCancel(context.Background())
			loopDone := make(chan struct{})
			go func() {
				gl.Run(loopCtx)
				close(loopDone)
			}()
			t.Cleanup(func() {
				stopLoop()
				select {
				case <-loopDone:
				case <-time.After(2 * time.Second):
					t.Error("game loop did not exit within 2s of cancel")
				}
			})

			held := make(chan struct{})
			release := make(chan struct{})
			heldErr := make(chan error, 1)
			go func() {
				heldErr <- cell.Engine.RunOnLoop(context.Background(), func() error {
					close(held)
					<-release
					cell.Engine.Players.Remove(cell.Engine.Players.ByUsername("alice"))
					return nil
				})
			}()
			select {
			case <-held:
			case <-time.After(2 * time.Second):
				t.Fatal("loop never picked up the holding job")
			}

			got := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				got <- lookup(ctx, coord)
			}()

			select {
			case r := <-got:
				close(release)
				t.Fatalf("lookup returned (online=%v, err=%v) while the cell's loop was held: it read the player registry off the loop goroutine",
					r.online, r.err)
			case <-time.After(150 * time.Millisecond):
			}

			close(release)
			if err := <-heldErr; err != nil {
				t.Fatalf("holding job: %v", err)
			}
			select {
			case r := <-got:
				if r.err != nil {
					t.Fatalf("lookup: %v", r.err)
				}
				if r.online {
					t.Fatal("lookup found alice after the loop removed her session: it did not observe loop-ordered state")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("lookup did not return after the loop was released")
			}
		})
	}
}
