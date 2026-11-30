// Package service — events.go defines the framework-emitted event types
// fired on the per-process service.Bus. Each type is a small POD struct
// with no shared inheritance; service authors subscribe via
// service.Subscribe[T](ctx.Bus, handler).
//
// Only SessionEnterEvent + SessionLeaveEvent are published by the engine
// (gateway login/disconnect paths). The player-spawn types are declared
// here so later wiring can land additively.
//
// Wire-stability: type names are registered with the event codec in
// init(); Go-level renames break the wire identity, as they do for the
// client wire types.
package service

func init() {
	RegisterEventType[SessionEnterEvent]()
	RegisterEventType[SessionLeaveEvent]()
	RegisterEventType[PlayerSpawnedEvent]()
	RegisterEventType[PlayerDespawnedEvent]()
}

// SessionEnterEvent fires after a successful auth login + cell dispatch.
// Published by the gateway. Consumed by services that need per-session
// state (chat presence, presence service, achievements, etc).
type SessionEnterEvent struct {
	ConnID    uint32
	UserID    string
	Username  string
	GatewayID string
}

// SessionLeaveEvent fires when a WS connection closes (clean disconnect,
// gateway crash recovery, kick, etc). Published by the gateway.
type SessionLeaveEvent struct {
	ConnID    uint32
	UserID    string // populated when known; empty for unauthenticated drops
	GatewayID string
}

// PlayerSpawnedEvent fires after a player's entity is created on its
// authoritative cell. Wired in a later phase (cell host integration).
type PlayerSpawnedEvent struct {
	UserID   string
	Username string
	CellID   string
	NetID    uint32
}

// PlayerDespawnedEvent fires when a player's entity is removed
// (disconnect, transfer, kick). Wired in a later phase.
type PlayerDespawnedEvent struct {
	UserID string
	NetID  uint32
}
