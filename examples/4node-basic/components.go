package main

import "github.com/mmokit/mmokit"

type PlayerName struct {
	Name string `net:"initial"`
}

// Tint is an entity's render colour, one byte per channel. The web renderer
// fills each circle from it; TintSystem animates it from cluster time.
type Tint struct {
	R uint8 `net:"u8"`
	G uint8 `net:"u8"`
	B uint8 `net:"u8"`
}

type BotBehavior struct {
	TicksUntilRetarget uint16
	Mode               uint8
}

type PlayerComponents struct {
	Name       *PlayerName
	MoveTarget *mmokit.MoveTarget
	Tint       *Tint
}

type BotComponents struct {
	Name       *PlayerName
	MoveTarget *mmokit.MoveTarget
	Tint       *Tint
	Behavior   *BotBehavior
}
