package mmotest

import (
	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit"
)

// WireSystem runs a system through the lifecycle the Process gives every
// system it builds for a cell (SetDeps, InitStage, BindQueries, Init,
// BuildQueries) without starting a Process. Use it in tests that drive a
// system by hand, for example with stage.TickOne. Pass a nil eng or stage for
// a system that does not need one; InitStage runs only when stage is non-nil.
func WireSystem(sys mmokit.System, w *ecs.World, eng *mmokit.Engine, stage *mmokit.Stage) {
	type depsInjectable interface {
		SetDeps(w *ecs.World, eng *mmokit.Engine)
	}
	type stageInjectable interface {
		InitStage(s *mmokit.Stage)
	}
	type queryBinder interface{ BindQueries(outer any) }
	type initializable interface{ Init() }
	type queryBuilder interface{ BuildQueries() }

	if di, ok := sys.(depsInjectable); ok {
		di.SetDeps(w, eng)
	}
	if si, ok := sys.(stageInjectable); ok && stage != nil {
		si.InitStage(stage)
	}
	if qb, ok := sys.(queryBinder); ok {
		qb.BindQueries(sys)
	}
	if i, ok := sys.(initializable); ok {
		i.Init()
	}
	if qb, ok := sys.(queryBuilder); ok {
		qb.BuildQueries()
	}
}
