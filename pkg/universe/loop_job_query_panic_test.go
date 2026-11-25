package universe

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mlange-42/ark/ecs"
)

// TestLoopJobSerializePanicReleasesWorldLock pins the rule that a RunOnLoop
// closure which walks a raw Ark query and calls SerializeEntity defers the
// query's Close. SerializeEntity runs every registered replicator's Scan, and
// Scan is game code: when it panics, the loop's job barrier
// (GameLoop.processAdminCmds) recovers the panic and keeps the cell running.
// Without the defer, the query never closes, Ark's world lock stays held, and
// the next structural change on that cell (a spawn in drainPendingPromotes, a
// command flush after any system) panics with "world locked" and faults the
// cell. Each case is one serializer that runs inside a loop job today.
func TestLoopJobSerializePanicReleasesWorldLock(t *testing.T) {
	cases := map[string]func(*Cell) error{
		"serializeAllEntities": func(c *Cell) error {
			_, err := serializeAllEntities(c)
			return err
		},
		"serializeQuadrantEntities": func(c *Cell) error {
			_, err := serializeQuadrantEntities(c, 0)
			return err
		},
		"collectBorderContextFor": func(c *Cell) error {
			_, err := c.Stage.collectBorderContextFor(0,
				func(ecs.Entity, float32, float32, bool, string) (bool, string) { return true, "" })
			return err
		},
	}
	for name, serialize := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, cell := newExecutorTestCoord(t)

			// A game replicator whose Scan panics while armed. Armed only
			// inside the job below, so the cell's own ticks never hit it.
			var armed atomic.Bool
			execOnLoop(t, cell, func() {
				cell.Stage.ReplicationRegistry().Register(ComponentReplicator{
					Scan: func(ecs.Entity) []byte {
						if armed.Load() {
							panic("game Scan panicked")
						}
						return nil
					},
				})
				spawnTestEntity(cell, 4242, 10, 10)
			})

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := cell.Engine.RunOnLoop(ctx, func() error {
				armed.Store(true)
				defer armed.Store(false)
				return serialize(cell)
			})
			if err == nil || !strings.Contains(err.Error(), "loop job panicked") {
				t.Fatalf("RunOnLoop = %v, want the recovered Scan panic", err)
			}

			locked := true
			execOnLoop(t, cell, func() {
				locked = cell.Engine.ECS.IsLocked()
				if locked {
					return
				}
				// The structural change a leaked lock would refuse.
				cell.Engine.ECS.RemoveEntity(cell.Engine.ECS.NewEntity())
			})
			if locked {
				t.Fatalf("%s: world still locked after a panicking Scan inside a loop job", name)
			}
		})
	}
}
