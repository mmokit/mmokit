package engine

import "golang.org/x/sys/unix"

// threadID is the calling OS thread's ID, for tests that check a goroutine
// stays on one locked thread.
func threadID() int { return unix.Gettid() }
