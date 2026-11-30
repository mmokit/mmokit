package main

const (
	TickRate     int     = 20
	CellsX       uint32  = 2
	CellsY       uint32  = 2
	CellSize     float32 = 2000.0
	AoIRadius    float32 = 1000.0
	PlayerRadius float32 = 20.0

	// Entity types
	KindPlayer uint8 = 1
	KindBot    uint8 = 2
)

// DefaultTint is the spawn-time entity colour, the same blue the renderer
// used before tint replication existed. TintSystem overwrites it on the
// entity's first tick.
var DefaultTint = Tint{R: 85, G: 136, B: 204}
