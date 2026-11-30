package game

import (
	"cmp"
	"slices"
	"testing"

	ecs "github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit"
	gamecomp "github.com/mmokit/mmokit/examples/space/internal/component"
	"github.com/mmokit/mmokit/examples/space/internal/item"
	"github.com/mmokit/mmokit/mmotest"
	"github.com/mmokit/mmokit/pkg/spatial"
)

// wireAbilitySystem constructs a freshly-wired AbilitySystem against
// gw.stage. Pre-registers Leashing on the ECS world so ApplyDamage can
// query it without tripping ark's locked-world first-touch panic (same
// rationale as wireAoESystem / wireProjectileSystem).
func wireAbilitySystem(t *testing.T, gw *GameWorld) *AbilitySystem {
	t.Helper()
	w := gw.stage.ECSWorld()
	_ = ecs.NewMap1[gamecomp.Leashing](w)

	sys := &AbilitySystem{}
	mmotest.WireSystem(sys, w, gw.eng, gw.stage)
	return sys
}

// spawnAbilityTestPlayer creates a player ship with the components the
// AbilitySystem query needs (PlayerInput, Selection, AbilitySet,
// Equipment) plus the basics (Position, NetworkID, EntityKind, Health,
// Shield, PlayerConn). Returns the rich Entity wrapper for mutation
// (e.g. setting AbilityCast / LastCastAim before ticking).
//
// w1/w2 set the player's Weapon1 / Weapon2 equipment slots — pass an
// item.PlasmaCannon / item.BeamMortarBattery to wire up PVE-v2 weapons.
func spawnAbilityTestPlayer(t *testing.T, gw *GameWorld, netID, connID uint32, x, y float32, w1, w2 uint32) mmokit.Entity {
	t.Helper()
	w := gw.stage.ECSWorld()
	mapper := ecs.NewMap5[
		mmokit.Position, mmokit.NetworkID, mmokit.EntityKind,
		gamecomp.Health, gamecomp.Shield,
	](w)
	handle := mapper.NewEntity(
		&mmokit.Position{X: x, Y: y},
		&mmokit.NetworkID{ID: netID},
		&mmokit.EntityKind{Type: gamecomp.KindShip},
		&gamecomp.Health{Current: 100, Max: 100},
		&gamecomp.Shield{Current: 0, Max: 0}, // shield down — projectile hits land on health
	)
	gw.stage.RegisterLiveNetID(netID, handle)
	e := mmokit.EntityFromECS(gw.stage, handle)
	mmokit.Set(e, mmokit.PlayerConn{ConnID: connID})
	mmokit.Set(e, gamecomp.PlayerInput{})
	mmokit.Set(e, gamecomp.Selection{})
	mmokit.Set(e, gamecomp.AbilitySet{})
	mmokit.Set(e, gamecomp.Equipment{Weapon1: w1, Weapon2: w2})
	mmokit.Set(e, mmokit.Rotation{})
	gw.Spatial.Register(spatial.Entry{Entity: handle, X: x, Y: y, Radius: 1})
	return e
}

// spawnAbilityTestNPC mirrors spawnAoETestNPC: an NPC at (x,y) with
// Health, Shield (down), NetworkID, an NPCAI marker, and a spatial-grid
// registration. The NPC is what skillshots will damage.
func spawnAbilityTestNPC(t *testing.T, gw *GameWorld, netID uint32, x, y float32) mmokit.Entity {
	t.Helper()
	w := gw.stage.ECSWorld()
	mapper := ecs.NewMap5[
		mmokit.Position, mmokit.NetworkID, mmokit.EntityKind,
		gamecomp.Health, gamecomp.Shield,
	](w)
	handle := mapper.NewEntity(
		&mmokit.Position{X: x, Y: y},
		&mmokit.NetworkID{ID: netID},
		&mmokit.EntityKind{Type: gamecomp.KindNPC},
		&gamecomp.Health{Current: 100, Max: 100},
		&gamecomp.Shield{Current: 0, Max: 0},
	)
	gw.stage.RegisterLiveNetID(netID, handle)
	e := mmokit.EntityFromECS(gw.stage, handle)
	mmokit.Set(e, gamecomp.NPCAI{})
	gw.Spatial.Register(spatial.Entry{Entity: handle, X: x, Y: y, Radius: 1})
	return e
}

// setAbilityCast queues an ability cast on the player's PlayerInput.
// Mirrors what CastAbility wire-input handler does in production: set
// the bit corresponding to `slot` on AbilityCast, and stamp the cursor
// world coords on LastCastAimX/Y so dispatchSkillshotLine /
// dispatchSkillshotGround pick up an aim vector.
func setAbilityCast(t *testing.T, player mmokit.Entity, slot uint8, aimX, aimY float32) {
	t.Helper()
	input := mmokit.Get[gamecomp.PlayerInput](player)
	if input == nil {
		t.Fatal("player missing PlayerInput component")
	}
	input.AbilityCast |= 1 << slot
	input.LastCastAimX = aimX
	input.LastCastAimY = aimY
}

// selectTarget primes the player's Selection so the AbilitySystem
// pre-dispatch gate (which reads Selection.EntityNetID for LockOn-mode
// abilities) passes. Skillshot-mode abilities ignore Selection, but the
// helper keeps the tests symmetric with the pre-rewrite locking flow.
func selectTarget(t *testing.T, player, target mmokit.Entity) {
	t.Helper()
	sel := mmokit.Get[gamecomp.Selection](player)
	if sel == nil {
		t.Fatal("player missing Selection component")
	}
	sel.EntityNetID = target.NetID()
}

// TestSkillshotLine_AimedAtTargetHits — fire a skillshot-line ability
// (PlasmaShot, slot 0 on PlasmaCannon) aimed at an NPC. The dispatch
// path spawns a Projectile, and ProjectileSystem damages the NPC
// after a few ticks of straight-line motion.
func TestSkillshotLine_AimedAtTargetHits(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)

	abSys := wireAbilitySystem(t, gw)
	projSys := wireProjectileSystem(t, gw)

	player := spawnAbilityTestPlayer(t, gw, 4001, 1, 0, 0,
		item.PlasmaCannon, 0)
	target := spawnAbilityTestNPC(t, gw, 4002, 20, 0)
	selectTarget(t, player, target)

	targetPos := mmokit.Get[mmokit.Position](target)
	setAbilityCast(t, player, gamecomp.AbilityQ, targetPos.X, targetPos.Y)

	// Tick 1: AbilitySystem dispatches the skillshot, spawning a projectile.
	gw.stage.TickOne(abSys, 0.05)

	// ProjectileSystem moves the bolt at ProjectileSpeed=50 u/s. Use many
	// small ticks so the projectile's hit-radius query catches the target
	// at (20,0); a single large dt would teleport it past.
	for range 20 {
		gw.stage.TickOne(projSys, 0.05)
		if hp := mmokit.Get[gamecomp.Health](target); hp.Current < 100 {
			break // hit registered
		}
	}

	if hp := mmokit.Get[gamecomp.Health](target); hp.Current >= 100 {
		t.Fatalf("expected target damaged by skillshot-line, got HP=%.1f", hp.Current)
	}
}

// TestSkillshotGround_DropsAoEAtCursor — MortarShell (TargetingSkillshotGround,
// secondary on item 108 → slot 3=R when 108 is in Weapon2) drops an
// AoEMarker at the cursor position. After the GroundCastDelay, AoESystem
// resolves the marker and damages everyone inside the splash radius.
func TestSkillshotGround_DropsAoEAtCursor(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)

	abSys := wireAbilitySystem(t, gw)
	aoeSys := wireAoESystem(t, gw)
	lifeSys := &mmokit.LifetimeSystem{}
	mmotest.WireSystem(lifeSys, gw.stage.ECSWorld(), gw.eng, gw.stage)

	player := spawnAbilityTestPlayer(t, gw, 4101, 1, 0, 0,
		0, item.BeamMortarBattery)
	// Target inside MortarShell range (40u) so the cursor clamp doesn't
	// move the splash center off the target.
	target := spawnAbilityTestNPC(t, gw, 4102, 30, 0)
	selectTarget(t, player, target)

	targetPos := mmokit.Get[mmokit.Position](target)
	setAbilityCast(t, player, gamecomp.AbilityR, targetPos.X, targetPos.Y)

	// Tick 1: AbilitySystem dispatches and queues SpawnAoEMarker via
	// Commands.Defer — the marker appears on the next system flush.
	gw.stage.TickOne(abSys, 0.05)

	// MortarShell GroundCastDelay=0.6s. Each tick: AoESystem checks
	// Lifetime≤0 (no-op while >0), then LifetimeSystem decrements. AoE
	// resolves on the tick after Lifetime hits ≤0; we stop early once
	// the target took damage.
	for range 12 {
		gw.stage.TickOne(aoeSys, 0.1)
		gw.stage.TickOne(lifeSys, 0.1)
		if hp := mmokit.Get[gamecomp.Health](target); hp.Current < 100 {
			break
		}
	}

	if hp := mmokit.Get[gamecomp.Health](target); hp.Current >= 100 {
		t.Fatalf("expected MortarShell splash to damage target, got HP=%.1f", hp.Current)
	}
}

// TestProjectilePierce_HitsTwoTargets — a PierceCount=2 projectile damages
// 3 targets in a line and despawns on the third. Skips the AbilitySystem
// dispatch path and spawns the projectile directly so the test pins the
// pierce semantics in ProjectileSystem, independent of any ability config.
func TestProjectilePierce_HitsTwoTargets(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)

	projSys := wireProjectileSystem(t, gw)

	t1 := spawnAbilityTestNPC(t, gw, 4201, 10, 0)
	t2 := spawnAbilityTestNPC(t, gw, 4202, 20, 0)
	t3 := spawnAbilityTestNPC(t, gw, 4203, 30, 0)

	gw.SpawnProjectile(0, 0, 100, 0, 1.0, gamecomp.ProjectileSpec{
		OwnerNetID:  0,
		Damage:      30,
		PierceCount: 2,
		Type:        gamecomp.ProjectileTypePlasma,
	})

	// Tick the projectile across all three targets. Speed=100 u/s, so
	// dt=0.4s covers 0→40u. Use multiple small ticks so each NPC is
	// inside the projectileHitRadius=4 query when the projectile crosses.
	for range 8 {
		gw.stage.TickOne(projSys, 0.05)
	}

	if hp := mmokit.Get[gamecomp.Health](t1); hp.Current >= 100 {
		t.Errorf("expected t1 damaged (1st hit): HP=%.1f", hp.Current)
	}
	if hp := mmokit.Get[gamecomp.Health](t2); hp.Current >= 100 {
		t.Errorf("expected t2 damaged (2nd hit, PierceCount=2 still allows): HP=%.1f", hp.Current)
	}
	if hp := mmokit.Get[gamecomp.Health](t3); hp.Current >= 100 {
		t.Errorf("expected t3 damaged (3rd and final hit): HP=%.1f", hp.Current)
	}
}

// TestCursorPick_PicksNearestEnemyToCursor — HomingMissile (CursorPick
// mode on PlasmaCannon secondary slot) fires with aim coords pointing
// at NPC `a`; the server picks `a` (nearest to cursor), not `b`. The
// projectile homes onto its assigned target so only `a` takes damage.
func TestCursorPick_PicksNearestEnemyToCursor(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)

	abSys := wireAbilitySystem(t, gw)
	projSys := wireProjectileSystem(t, gw)

	player := spawnAbilityTestPlayer(t, gw, 5001, 1, 0, 0,
		item.PlasmaCannon, 0)
	// Both NPCs are inside the cursorPick search radius (5u) of NPC a's
	// position, and both are inside HomingMissile.Range=50 from caster.
	// Aim is exactly on a → server must pick a.
	a := spawnAbilityTestNPC(t, gw, 5002, 20, 0)
	b := spawnAbilityTestNPC(t, gw, 5003, 22, 3)

	aX, aY := a.Pos()
	setAbilityCast(t, player, gamecomp.AbilityW, aX, aY)

	// Tick 1: AbilitySystem dispatches cursor-pick, spawns homing missile
	// targeting a.
	gw.stage.TickOne(abSys, 0.05)

	// HomingMissile speed=30 u/s; target a is at 20u → ~0.67s travel.
	// Use small ticks so the projectile's hit-radius query catches a.
	for range 20 {
		gw.stage.TickOne(projSys, 0.05)
		if hp := mmokit.Get[gamecomp.Health](a); hp.Current < 100 {
			break
		}
	}

	if hp := mmokit.Get[gamecomp.Health](a); hp.Current >= 100 {
		t.Fatalf("expected target a (cursor-picked) damaged; got HP=%.1f", hp.Current)
	}
	if hp := mmokit.Get[gamecomp.Health](b); hp.Current < 100 {
		t.Fatalf("expected target b NOT damaged; got HP=%.1f", hp.Current)
	}
}

// TestCursorPick_EmptySpaceMisses — aim in empty space far from any
// entity. dispatchCursorPick returns false → executeAbility's caller
// does NOT stamp the cooldown, so AbilitySet.Cooldowns[slot] stays 0.
func TestCursorPick_EmptySpaceMisses(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)

	abSys := wireAbilitySystem(t, gw)

	player := spawnAbilityTestPlayer(t, gw, 5101, 1, 0, 0,
		item.PlasmaCannon, 0)

	// Aim far from any spawned entity; cursorPick's 5u radius is empty.
	setAbilityCast(t, player, gamecomp.AbilityW, 500.0, 500.0)

	gw.stage.TickOne(abSys, 0.05)

	ab := mmokit.Get[gamecomp.AbilitySet](player)
	if ab == nil {
		t.Fatal("player missing AbilitySet component")
	}
	if ab.Cooldowns[gamecomp.AbilityW] > 0 {
		t.Fatalf("expected slot W cooldown refunded (miss), got %v",
			ab.Cooldowns[gamecomp.AbilityW])
	}
}

// TestSelection_LeftClickSetsSelection — Selection round-trip: set
// EntityNetID, verify read; clear, verify cleared. Mirrors the
// SelectTarget wire-input handler's effect on the player's Selection
// component without exercising the full network path.
func TestSelection_LeftClickSetsSelection(t *testing.T) {
	gw, _ := newTestGameWorld()

	player := spawnAbilityTestPlayer(t, gw, 5201, 1, 0, 0, 0, 0)
	target := spawnAbilityTestNPC(t, gw, 5202, 10, 0)

	sel := mmokit.Get[gamecomp.Selection](player)
	if sel == nil {
		t.Fatal("player missing Selection component")
	}

	sel.EntityNetID = target.NetID()
	if got := mmokit.Get[gamecomp.Selection](player).EntityNetID; got != target.NetID() {
		t.Fatalf("expected selection=%v got %v", target.NetID(), got)
	}

	sel.EntityNetID = 0
	if got := mmokit.Get[gamecomp.Selection](player).EntityNetID; got != 0 {
		t.Fatalf("expected cleared selection; got %v", got)
	}
}

// TestAbility_BeamClipsAtLOSWall — a SustainedBeam channel aimed at an
// NPC must not deliver per-tick damage when a LayerStatic wall sits
// between caster and target. Without the wall, the same setup damages
// the NPC — that's the positive baseline sub-test. The LOS gate lives
// in tickChannels and uses the wider LayerStatic|LayerProp mask so
// asteroids (props) also block beam damage.
func TestAbility_BeamClipsAtLOSWall(t *testing.T) {
	run := func(t *testing.T, withWall bool) float32 {
		t.Helper()
		gw, _ := newTestGameWorld()
		mmokit.Handle(gw.stage, damageHandler)

		abSys := wireAbilitySystem(t, gw)

		// BeamMortarBattery primary = SustainedBeam (Range=30, Damage=4,
		// ChannelTickRate=10).
		player := spawnAbilityTestPlayer(t, gw, 6001, 1, 0, 0,
			item.BeamMortarBattery, 0)

		// Target sits 20u along +x — inside Range=30. NPC's spatial
		// entry has Layer=0 (test default) so it never matches the
		// LayerStatic|LayerProp raycast mask. That's exactly the case
		// the LOS gate is built for: the target is NOT itself a
		// blocker; only OTHER colliders should clip the beam.
		target := spawnAbilityTestNPC(t, gw, 6002, 20, 0)

		// Caster facing matches aim direction (along +x) so the ±120°
		// arc check in tickChannels passes.
		rot := mmokit.Get[mmokit.Rotation](player)
		rot.SetYaw(0)

		// Bypass dispatchSkillshotChannel + queued Commands so the test
		// is deterministic on a single tick — attach Channeling directly
		// with NextTickIn=0 so the very first tick is a damage tick.
		mmokit.Set(player, gamecomp.Channeling{
			SlotID:        gamecomp.AbilityQ, // BeamMortarBattery primary → slot Q
			RemainingTime: 3.0,
			NextTickIn:    0,
			AimX:          20,
			AimY:          0,
		})

		if withWall {
			// LayerStatic wall at (10,0) — sits squarely between caster
			// (0,0) and target (20,0). Mirrors the wall pattern in
			// system_npc_ai_test.go::TestNPCAI_LOSBlockedTargetNotAcquired.
			wallW := gw.stage.ECSWorld()
			wallE := wallW.NewEntity()
			gw.Spatial.Register(spatial.Entry{
				Entity: wallE,
				X:      10, Y: 0,
				Radius: 12, Width: 10, Height: 20,
				Shape: mmokit.ShapeBox, Layer: spatial.LayerStatic,
			})
		}

		// One tick of AbilitySystem runs tickChannels — the damage gate
		// fires (NextTickIn=0) and the LOS gate either lets it through
		// or suppresses it.
		gw.stage.TickOne(abSys, 0.05)

		hp := mmokit.Get[gamecomp.Health](target)
		if hp == nil {
			t.Fatal("target missing Health after tick")
		}
		return hp.Current
	}

	// Positive baseline — beam lands.
	if got := run(t, false); got >= 100 {
		t.Fatalf("baseline (no wall): expected beam to damage target, got HP=%.1f", got)
	}

	// LOS gate — wall absorbs the beam.
	if got := run(t, true); got < 100 {
		t.Fatalf("LOS clip: expected wall to block beam (HP=100), got HP=%.1f", got)
	}
}

// TestMining_RequiresSelection — without a selection, MiningBeam toggle
// dispatch is refused by the inside-dispatchByType selection gate;
// MiningLaser.Beams[0].Active stays false and the replicated
// ActiveMining mirror is not flipped on.
func TestMining_RequiresSelection(t *testing.T) {
	gw, _ := newTestGameWorld()

	abSys := wireAbilitySystem(t, gw)

	player := spawnAbilityTestPlayer(t, gw, 5301, 1, 0, 0,
		item.StarterMiningLaser, 0)
	// Attach MiningLaser + ActiveMining so the toggle path doesn't bail
	// out early on missing components — we want the test to hit the
	// selection-required branch specifically.
	mmokit.Set(player, gamecomp.MiningLaser{})
	mmokit.Set(player, gamecomp.ActiveMining{})
	// No selection set — sel.EntityNetID == 0 → toggle should bail.

	setAbilityCast(t, player, gamecomp.AbilityQ, 0, 0)
	gw.stage.TickOne(abSys, 0.05)

	laser := mmokit.Get[gamecomp.MiningLaser](player)
	if laser == nil {
		t.Fatal("player missing MiningLaser component after spawn")
	}
	if laser.Beams[0].Active {
		t.Fatal("expected MiningBeam slot 0 NOT active without selection")
	}
	active := mmokit.Get[gamecomp.ActiveMining](player)
	if active != nil && active.Beam0Active {
		t.Fatal("expected ActiveMining.Beam0Active still false without selection")
	}
}

// equipmentAbility is one castable ability of a registered equipment item.
type equipmentAbility struct {
	def    *item.ItemDef
	slot   uint8
	params *item.AbilityParams
}

// registeredEquipmentAbilities lists every ability that every registered
// equipment item grants, in item-ID order, with the ability slot it fires
// from. Weapons are placed in Weapon1 (Q and W). Tests that enumerate this
// list cover a newly registered item without being edited.
func registeredEquipmentAbilities(t *testing.T) []equipmentAbility {
	t.Helper()
	item.Init()
	defs := item.AllEquipment()
	slices.SortFunc(defs, func(a, b *item.ItemDef) int { return cmp.Compare(a.ID, b.ID) })
	var out []equipmentAbility
	for _, def := range defs {
		eq := equipmentFor(t, def)
		physical := item.SlotWeapon1
		switch def.EquipSlot {
		case item.SlotShield, item.SlotThruster:
			physical = def.EquipSlot
		}
		primary, secondary, hasSecondary := item.SlotToAbilitySlots(physical)
		slots := []uint8{primary}
		if hasSecondary {
			slots = append(slots, secondary)
		}
		for _, slot := range slots {
			if params := resolveAbilityParams(&eq, slot); params != nil {
				out = append(out, equipmentAbility{def: def, slot: slot, params: params})
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("no equipment abilities registered")
	}
	return out
}

// equipmentFor returns an Equipment with def in the slot it fits.
func equipmentFor(t *testing.T, def *item.ItemDef) gamecomp.Equipment {
	t.Helper()
	switch def.EquipSlot {
	case item.SlotWeapon, item.SlotWeapon1, item.SlotWeapon2:
		return gamecomp.Equipment{Weapon1: def.ID}
	case item.SlotShield:
		return gamecomp.Equipment{Shield: def.ID}
	case item.SlotThruster:
		return gamecomp.Equipment{Thruster: def.ID}
	}
	t.Fatalf("item %d (%s): unhandled equip slot %d", def.ID, def.Name, def.EquipSlot)
	return gamecomp.Equipment{}
}

// TestAbilityLockGateAppliesOnlyToLockOn pins the pre-dispatch gate in
// AbilitySystem.Update: only a TargetingLockOn ability in slots Q-R needs a
// live Selection. Self, skillshot and cursor-pick abilities aim with the
// cursor and must dispatch with nothing selected; gating them swallows the
// press silently. The mining-beam toggle is the one LockOn exemption, so that
// switching a beam off always works.
//
// Every registered equipment ability is cast with no selection, so a new item
// or mode is covered without editing this test.
func TestAbilityLockGateAppliesOnlyToLockOn(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)
	abSys := wireAbilitySystem(t, gw)

	modesSeen := map[item.TargetingMode]bool{}
	for i, ab := range registeredEquipmentAbilities(t) {
		netID := uint32(4900 + i)
		player := spawnAbilityTestPlayer(t, gw, netID, uint32(100+i), 0, float32(i)*50, 0, 0)
		*mmokit.Get[gamecomp.Equipment](player) = equipmentFor(t, ab.def)
		// Nothing selected; aim well away from every entity.
		setAbilityCast(t, player, ab.slot, 40, float32(i)*50+40)

		gw.stage.TickOne(abSys, 0.05)

		dispatched := false
		for _, action := range abSys.deferred {
			if action.casterNetID == netID && action.slot == ab.slot {
				dispatched = true
			}
		}
		gated := ab.slot <= gamecomp.AbilityR &&
			ab.params.Mode == item.TargetingLockOn &&
			ab.params.Type != item.AbilityTypeMiningBeam
		if dispatched == gated {
			t.Errorf("item %d %q slot %d mode %d: dispatched=%v with no selection, want %v",
				ab.def.ID, ab.params.Name, ab.slot, ab.params.Mode, dispatched, !gated)
		}
		modesSeen[ab.params.Mode] = true
	}

	for _, mode := range []item.TargetingMode{
		item.TargetingSelf, item.TargetingLockOn, item.TargetingSkillshotLine,
		item.TargetingSkillshotGround, item.TargetingSkillshotChannel, item.TargetingCursorPick,
	} {
		if !modesSeen[mode] {
			t.Errorf("no registered ability uses targeting mode %d; this test no longer covers it", mode)
		}
	}
}

// TestEveryProjectileAbilityHasSpeed casts every registered equipment ability
// at an enemy and checks each projectile it spawns. A projectile-firing
// ability with ProjectileSpeed 0 spawns with zero velocity and zero lifetime,
// so it despawns on the next tick without being seen or hitting anything.
// The test observes the spawn rather than listing which abilities fire
// projectiles, so a new projectile ability or fire path is covered too.
func TestEveryProjectileAbilityHasSpeed(t *testing.T) {
	gw, _ := newTestGameWorld()
	mmokit.Handle(gw.stage, damageHandler)
	abSys := wireAbilitySystem(t, gw)
	w := gw.stage.ECSWorld()

	firingModes := map[item.TargetingMode]bool{}
	for i, ab := range registeredEquipmentAbilities(t) {
		netID := uint32(5900 + 2*i)
		y := float32(i) * 50
		player := spawnAbilityTestPlayer(t, gw, netID, uint32(200+i), 0, y, 0, 0)
		*mmokit.Get[gamecomp.Equipment](player) = equipmentFor(t, ab.def)
		target := spawnAbilityTestNPC(t, gw, netID+1, 10, y)
		selectTarget(t, player, target)
		setAbilityCast(t, player, ab.slot, 10, y)

		gw.stage.TickOne(abSys, 0.05)

		filter := ecs.NewFilter3[gamecomp.ProjectileSpec, mmokit.Velocity, mmokit.Lifetime](w)
		q := filter.Query()
		for q.Next() {
			spec, vel, life := q.Get()
			if spec.OwnerNetID != netID {
				continue
			}
			firingModes[ab.params.Mode] = true
			if (vel.X == 0 && vel.Y == 0 && vel.Z == 0) || life.Remaining <= 0 {
				t.Errorf("item %d %q slot %d mode %d fired a projectile with velocity (%g,%g) and lifetime %g: set ProjectileSpeed > 0 (it is %g)",
					ab.def.ID, ab.params.Name, ab.slot, ab.params.Mode,
					vel.X, vel.Y, life.Remaining, ab.params.ProjectileSpeed)
			}
		}
		q.Close()
	}

	// Both fire paths (fireProjectile and fireProjectileToward) must have been
	// exercised, or the check above proved nothing about one of them.
	for _, mode := range []item.TargetingMode{item.TargetingSkillshotLine, item.TargetingCursorPick} {
		if !firingModes[mode] {
			t.Errorf("no registered ability in targeting mode %d fired a projectile", mode)
		}
	}
}
