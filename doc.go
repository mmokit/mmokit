// Package mmokit is the game-facing facade for the mmokit MMO framework.
//
// The framework reduces game development to five primitives:
//
//  1. Entity   — a value handle that's transparent across cell boundaries.
//  2. Get/Set  — generic component access on an entity.
//  3. Spawn    — create entities of a registered kind at a position.
//  4. Nearby   — iterate entities within a radius on the spatial grid.
//  5. Send     — deliver a typed message to an entity, regardless of which
//     cell currently owns it. Handlers register via Handle[M].
//
// Per-tick game logic lives in systems. A system embeds SystemBase, declares
// Query[Bundle] fields, which the framework discovers and builds, fetches
// per-cell state in Init, and iterates in Update:
//
//	type ShieldRegenSystem struct {
//	    mmokit.SystemBase
//	    shields mmokit.Query[struct{ Shield *Shield }]
//	}
//
//	func (s *ShieldRegenSystem) Update(dt float32) {
//	    for _, b := range s.shields.Iter {
//	        b.Shield.Current = min(b.Shield.Current+b.Shield.Regen*dt, b.Shield.Max)
//	    }
//	}
//
//	process.AddSystem(mmokit.NewSystem(&ShieldRegenSystem{}))
//
// Queries exclude Ghost and Replica entities unless Init configures them
// otherwise. Queue structural changes (spawn, despawn, add or remove a
// component) through s.Commands(); the engine flushes them after each system.
// Direct ECS access (RawWorld) is available as a labeled escape hatch.
//
// # Tick phases
//
// A cell's tick runs the systems added with AddSystem in registration order
// (the Simulate phase), then the Lifecycle phase, then the removal flush.
// Systems added with AddLifecycleSystem run in the Lifecycle phase: after
// every Simulate system, before removals flush. It is the place for
// post-simulation observers such as a death observer, which must see all of
// the tick's damage and whose removals must land in the same tick:
//
//	process.AddLifecycleSystem(mmokit.NewSystem(&DeathObserverSystem{}))
//
// Removals a lifecycle system requests land in that tick's flush; commands it
// queues apply at the next tick's first system boundary.
//
// # Per-stage registration
//
// Systems and lifecycle systems are instantiated once per cell (one *Stage
// each), including the stages dynamic partitioning creates at runtime: cell
// splits, merges and host migrations. Message handlers register against one
// *Stage with Handle; the All-suffix variant replays the registration onto
// every Stage, including stages created by future splits:
//
//	mmokit.HandleAll(world, applyDamage)
//
// See docs/archive/superpowers/specs/2026-05-03-entity-message-passing-design.md
// for the design rationale of entity message passing.
//
// # Example: deal damage that works regardless of cell boundaries
//
//	type Damage struct {
//	    Amount float32
//	    Source mmokit.Entity
//	    Dealt  float32  // result, mutated by handler
//	}
//
//	mmokit.Handle(stage, func(target mmokit.Entity, msg *Damage) {
//	    h := mmokit.Get[Health](target); if h == nil { return }
//	    h.Current -= msg.Amount
//	    msg.Dealt = msg.Amount
//	})
//
//	// Anywhere in game code (the call routes locally if target is on this
//	// cell, or wire-ships to the authoritative cell if target is a replica):
//	target.Send(&Damage{Amount: 25, Source: caster})
//
// Prefer Send with a pointer (&Damage{...}) over a value (Damage{...}) — the
// pointer form skips the boxing reflect allocation that the value form needs
// to give the handler a mutable address.
//
// In addition to the new five primitives, the package re-exports types from
// all pkg/ sub-packages so games can use one import instead of 5–7 aliased
// ones. For ECS queries and custom systems, also import
// "github.com/mlange-42/ark/ecs" since generic types like ecs.Map1[T] and
// ecs.Filter2[A,B] cannot be aliased.
package mmokit
