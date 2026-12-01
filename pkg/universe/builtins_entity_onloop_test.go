package universe

import (
	"context"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
)

// TestFindCellOwningNetID_RunsOnLoop pins that the admin entity commands'
// owner lookup reads each cell's netID index on that cell's own loop
// goroutine, not on the admin goroutine (evidence §7 hole #15).
//
// The index is mutex-guarded, so an off-loop read is not a memory race the
// detector can see; it is a loop-ownership violation that answers from the
// middle of a tick. The test makes that observable deterministically: it holds
// the cell's loop inside a job, asks for the owner, and has the held job
// despawn the entity before it returns. A lookup that runs on the loop queues
// behind the held job, cannot return while the loop is held, and then sees the
// despawn. A lookup that runs on the caller's goroutine returns immediately
// with an owner the loop is about to retire.
func TestFindCellOwningNetID_RunsOnLoop(t *testing.T) {
	coord := newTestCoordWithStage(t, "0_0", "host-a")
	cell := coord.CellByID("0_0")
	stage := cell.Stage
	stage.Spawn(component.Position{X: 10, Y: 10}, component.EntityKind{Type: 1})
	netID := findFirstLiveNetID(t, stage)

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

	// Hold the loop. The held job despawns the entity once released, so
	// anything that runs on the loop after it sees no owner.
	held := make(chan struct{})
	release := make(chan struct{})
	heldErr := make(chan error, 1)
	go func() {
		heldErr <- cell.Engine.RunOnLoop(context.Background(), func() error {
			close(held)
			<-release
			entity, _, _ := stage.LookupNetID(netID)
			stage.MarkForRemoval(entity)
			cell.Engine.FlushRemovals()
			return nil
		})
	}()
	select {
	case <-held:
	case <-time.After(2 * time.Second):
		t.Fatal("loop never picked up the holding job")
	}

	type lookup struct {
		cellID string
		found  bool
		err    error
	}
	got := make(chan lookup, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, err := findCellOwningNetID(ctx, coord, netID)
		r := lookup{found: c != nil, err: err}
		if c != nil {
			r.cellID = string(c.MeshID())
		}
		got <- r
	}()

	// The lookup must not complete while the owning cell's loop is held: an
	// on-loop read cannot run until the loop is free.
	select {
	case r := <-got:
		close(release)
		t.Fatalf("findCellOwningNetID returned (cell %q, found=%v, err=%v) while the owning cell's loop was held: the lookup ran off the loop goroutine",
			r.cellID, r.found, r.err)
	case <-time.After(150 * time.Millisecond):
	}

	close(release)
	if err := <-heldErr; err != nil {
		t.Fatalf("holding job: %v", err)
	}
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("findCellOwningNetID: %v", r.err)
		}
		if r.found {
			t.Fatalf("findCellOwningNetID found netID %d on %q after the loop despawned it: the lookup did not observe loop-ordered state",
				netID, r.cellID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("findCellOwningNetID did not return after the loop was released")
	}
}
