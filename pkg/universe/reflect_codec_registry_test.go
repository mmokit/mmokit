package universe

import (
	"reflect"
	"sync"
	"testing"
)

// TestReflectCodecRegistryConcurrentRegisterLookup pins that registration and
// lookup are safe to interleave: LookupReflectCodec runs on every cell loop on
// a host while a late RegisterReflectCodec (a test, a plugin's init) installs
// a codec. Run it under -race; an unsynchronized map read fails it there.
func TestReflectCodecRegistryConcurrentRegisterLookup(t *testing.T) {
	type regA struct{ V uint32 }
	type regB struct{ V uint32 }
	codec := &ReflectCodec{Size: func() int { return 4 }}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = LookupReflectCodec(reflect.TypeFor[regA]())
				_ = LookupReflectCodec(reflect.TypeFor[regB]())
			}
		})
	}
	for range 200 {
		RegisterReflectCodec(reflect.TypeFor[regA](), codec)
		RegisterReflectCodec(reflect.TypeFor[regB](), codec)
	}
	close(stop)
	wg.Wait()

	if got := LookupReflectCodec(reflect.TypeFor[regA]()); got != codec {
		t.Fatalf("LookupReflectCodec(regA) = %p, want the registered codec %p", got, codec)
	}
}
