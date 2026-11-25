// Package mmokit is a doclint fixture. See docs/guide.md, docs/guide.md#getting-started,
// docs/guide.md §2.1, MOD-0.1, MOD-0.2 and CE-001.
package mmokit

// Base is embedded so that its methods are promoted.
type Base struct{}

// Reset is promoted to Thing.
func (b *Base) Reset() {}

// Closer is an interface member.
type Closer interface{ Close() }

// Thing has a field, a promoted method and a method.
type Thing struct {
	Base
	Name  string
	Inner Closer
}

// Run is a method.
func (t *Thing) Run() {}

// NewThing is a generic constructor.
func NewThing[T any](T) *Thing { return &Thing{} }

// Step declares a function-local bundle type.
func Step() {
	type bundle struct{ Pos *Thing }
	_ = bundle{}
}

// holder has an anonymous struct element, like a query bundle.
var holder []struct{ Slot *Thing }
