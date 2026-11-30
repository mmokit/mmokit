package main

import (
	"context"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/mmotest"
)

// TestBotsCommandDuringSplit runs `bot.list` continuously on the host that owns
// cell_0_0 while the coordinator splits that cell and merges it back. The split
// and merge rewrite the host's cell set from the MeshControl goroutine, so the
// command must read it through the process's locked snapshot accessor; ranging
// the exported map directly is the data race of evidence §7 hole #16, which the
// race detector reports here. A cell that retires between the snapshot and its
// loop job is skipped, not reported as a command failure.
func TestBotsCommandDuringSplit(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-process mesh test; skipped in -short mode")
	}

	cluster := buildTestCluster(t)
	host := cluster.Hosts[hostA] // owns cell_0_0 and cell_1_0
	reg := host.CmdRegistry()
	if err := registerBotCommands(host, reg); err != nil {
		t.Fatalf("registerBotCommands: %v", err)
	}
	list, ok := reg.Lookup("bot.list")
	if !ok {
		t.Fatal("bot.list not registered")
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	var (
		calls int
		errs  []error
	)
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			res, err := list.Handler(ctx, &mmokit.CommandEnv{}, botListArgs{})
			cancel()
			calls++
			if err != nil {
				errs = append(errs, err)
				continue
			}
			rows := res.(botListResult).Cells
			for i := 1; i < len(rows); i++ {
				if rows[i-1].Cell >= rows[i].Cell {
					errs = append(errs, &rowOrderError{prev: rows[i-1].Cell, next: rows[i].Cell})
				}
			}
		}
	}()

	parent := mmokit.CellID{X: 0, Y: 0}
	mustSplit(t, cluster, parent)
	mustMerge(t, cluster, parent.Children()[0])
	// bot.list reads each cell on its loop, so the reader may be waiting on a
	// driven loop job: keep stepping until it has stopped.
	mmotest.DriveUntilDone(t, cluster.driver, e2eStepPace, loopJobTimeout, func() {
		close(stop)
		<-done
	})

	if calls == 0 {
		t.Fatal("bot.list never ran during the split and merge")
	}
	for _, err := range errs {
		t.Errorf("bot.list during split/merge: %v", err)
	}
	t.Logf("bot.list ran %d times across a split and a merge", calls)
}

type rowOrderError struct{ prev, next string }

func (e *rowOrderError) Error() string {
	return "rows not strictly sorted by cell: " + e.prev + " then " + e.next
}
