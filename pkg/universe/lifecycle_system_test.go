package universe

import (
	"fmt"
	"sync"
	"testing"

	"github.com/mmokit/mmokit/pkg/engine"
)

// lifecycleProbeSink records which cells ran a lifecycle probe, and whether
// any probe ran before its Init.
type lifecycleProbeSink struct {
	mu     sync.Mutex
	ran    map[MeshCellID]int
	uninit int
}

func (s *lifecycleProbeSink) record(cell MeshCellID, ready bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ran[cell]++
	if !ready {
		s.uninit++
	}
}

func (s *lifecycleProbeSink) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ran = map[MeshCellID]int{}
}

func (s *lifecycleProbeSink) ranOn(cell MeshCellID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ran[cell] > 0
}

type lifecycleProbe struct {
	SystemBase
	sink  *lifecycleProbeSink
	ready bool
}

func (s *lifecycleProbe) Init() { s.ready = true }

func (s *lifecycleProbe) Update(float32) { s.sink.record(s.Stage().CellID(), s.ready) }

func waitLifecycleRan(t *testing.T, d *engine.TickDriver, sink *lifecycleProbeSink, cell MeshCellID, after string) {
	t.Helper()
	driveUntil(t, d, loopJobTimeout, fmt.Sprintf("%s: a lifecycle system to run on %s", after, cell), func() bool {
		return sink.ranOn(cell)
	})
}

// TestLifecycleSystemsRunOnSplitAndMergedCells pins that AddLifecycleSystem
// registrations reach every cell a Process creates, not only the cells Build
// makes: the children a split creates (on both hosts) and the survivor of a
// merge each run their own initialized instance. The removed per-stage tick
// callbacks got this coverage by replaying through OnStageInit; lifecycle
// systems get it from createNode, which every cell-creation path shares.
func TestLifecycleSystemsRunOnSplitAndMergedCells(t *testing.T) {
	sink := &lifecycleProbeSink{ran: map[MeshCellID]int{}}
	probe := engine.SystemDef{
		Name:    "LifecycleProbe",
		Factory: func() engine.System { return &lifecycleProbe{sink: sink} },
	}
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:           2,
		CellsY:           2,
		CellSize:         1024,
		HostIDs:          []string{"host-a", "host-b"},
		LifecycleSystems: []engine.SystemDef{probe},
		Driven:           true,
	})
	coord := fx.Coord()
	d := fx.Driver()
	parent := CellID{X: 0, Y: 0}
	waitLifecycleRan(t, d, sink, parent.MeshID(), "after Build")

	var err error
	driveUntilDone(t, d, splitTimeout, func() { err = coord.SplitCell(parent, true) })
	if err != nil {
		t.Fatalf("SplitCell: %v", err)
	}
	sink.reset()
	children := parent.Children()
	hosts := map[string]bool{}
	for _, ch := range children {
		waitLifecycleRan(t, d, sink, ch.MeshID(), "after split")
		hosts[fx.CellOwner(string(ch.MeshID()))] = true
	}
	t.Logf("split children hosted on %v", hosts)

	driveUntilDone(t, d, splitTimeout, func() { err = coord.MergeCell(children[0], true) })
	if err != nil {
		t.Fatalf("MergeCell: %v", err)
	}
	sink.reset()
	waitLifecycleRan(t, d, sink, parent.MeshID(), "after merge")

	sink.mu.Lock()
	uninit := sink.uninit
	sink.mu.Unlock()
	if uninit != 0 {
		t.Fatalf("lifecycle systems ran %d time(s) before Init", uninit)
	}
}
