//go:build race

package mmotest

// raceEnabled is true under -race. The race detector allocates on its own, so
// RunSystem runs every tick but does not assert the allocation count.
const raceEnabled = true
