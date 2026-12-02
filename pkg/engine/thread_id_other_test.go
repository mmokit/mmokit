//go:build !linux

package engine

// threadID reports -1 where the thread ID is not portably available; tests
// skip their locked-thread check on it.
func threadID() int { return -1 }
