package universe

import (
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
)

// ReflectCodec is a custom encoder/decoder for a specific reflect.Type.
// Plug in when the default reflection path can't handle a type — the
// canonical example is mmokit.Entity, which contains a *Stage pointer the
// reflective codec would reject, but which we want to wire-encode as its
// uint32 NetID.
//
// Encode writes the field value to buf at offset 0; Size returns the byte
// width on the wire (fixed-size only for now); Decode reads from data at
// offset 0. The stage parameter on Decode threads stage context to codecs
// that need it (e.g. mmokit.Entity's NetID resolution via EntityByNetID).
//
// Decode is handed exactly Size() bytes and must still verify that, because it
// is the last checked step before wire bytes become a Go value: the caller can
// guarantee the length but not that the codec agrees about it. Return an error
// rather than panicking — this runs on pre-authentication ingress goroutines
// with no recover above them (docs/archive/roadmap-2026-08.md §6.3).
type ReflectCodec struct {
	Size   func() int
	Encode func(buf []byte, v reflect.Value)
	Decode func(stage *Stage, data []byte, v reflect.Value) error
}

// The registry is copy-on-write: LookupReflectCodec runs per struct field on
// every encode and decode, on every cell loop of a host at once, so it loads
// an immutable map with one atomic read. A shared RWMutex here cost 76% of
// parallel marshal CPU in reader-count contention and scaled 1.02x on 20
// threads (evidence-2026-11-25.md §3.1). Registration is rare (init time) and
// copies the map under codecsWriteMu, which serializes writers only.
var (
	codecsWriteMu sync.Mutex
	codecs        atomic.Pointer[map[reflect.Type]*ReflectCodec]
)

// RegisterReflectCodec installs a custom codec for type t. Call from init().
// Subsequent ReflectMarshal/ReflectUnmarshalOnStage calls on structs with
// fields of type t delegate to the codec instead of the default reflection
// path.
func RegisterReflectCodec(t reflect.Type, codec *ReflectCodec) {
	codecsWriteMu.Lock()
	defer codecsWriteMu.Unlock()
	next := make(map[reflect.Type]*ReflectCodec)
	if cur := codecs.Load(); cur != nil {
		maps.Copy(next, *cur)
	}
	next[t] = codec
	codecs.Store(&next)
}

// LookupReflectCodec returns the registered codec for t, or nil if none. It
// takes no lock.
func LookupReflectCodec(t reflect.Type) *ReflectCodec {
	m := codecs.Load()
	if m == nil {
		return nil
	}
	return (*m)[t]
}
