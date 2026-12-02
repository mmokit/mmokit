package engine

// Config holds platform-level configuration.
type Config struct {
	ListenAddr string
	UDPAddr    string
	TickRate   int

	// Gravity is the SIGNED acceleration along Z applied to entities whose
	// component.Motion mode is not MoveFly, in world units per second
	// squared. NEGATIVE pulls down: Earth is about -9.81. Zero disables it,
	// which is every 2D process.
	//
	// Signed rather than a magnitude, matching the convention Unity and
	// Unreal use, and stated in capitals because the ambiguity is not
	// theoretical: "downward acceleration along -Z" was the original wording
	// and examples/cube3d read it as a vector component while the integrator
	// read it as a magnitude, so every cube accelerated upward off the map.
	//
	// It lives here, copied from the process config at cell construction,
	// for the same reason TickRate does: pkg/system cannot import
	// pkg/universe, and a system reaches its cell's configuration through
	// Engine().Config.
	Gravity float32

	// SystemAllocSampling turns on per-system allocation sampling: the loop
	// reads the runtime's process-wide heap-object counter
	// (/gc/heap/allocs:objects) around every system and exports the
	// difference as mmokit_system_allocs_total{node,system}. Off by default.
	// The counter covers every goroutine in the process and the runtime
	// publishes it in span-sized batches, so the numbers are statistical:
	// meaningful as rates over many ticks on a process running one cell
	// loop, and never exact per tick. mmotest.RunSystem is the precise
	// per-system signal. Copied from the process config (the
	// --system-alloc-sampling flag) at cell construction.
	SystemAllocSampling bool

	// DilationFloor is the dilation factor (steps run ÷ slots elapsed over
	// the last second of steps, endstate §4.5) below which the cell is
	// marked overloaded: mmokit_tick_overloaded reads 1, the onset is
	// logged, and the placement controller is to treat the cell as a split
	// or migrate candidate (endstate §10.5). Zero, or anything outside
	// (0, 1], means defaultDilationFloor. Copied from the process config at
	// cell construction.
	DilationFloor float64
}

// DefaultConfig returns sensible defaults for the platform.
func DefaultConfig() Config {
	return Config{
		ListenAddr: ":8080",
		UDPAddr:    ":9000",
		TickRate:   20,
	}
}
