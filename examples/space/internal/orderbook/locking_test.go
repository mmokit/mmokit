package orderbook

import (
	"reflect"
	"testing"
)

// TestServiceExportsNoUnlockedAccessors: Service guards books and orders with
// one mutex, and its exported methods are the locked API. GetBook and
// OrderCount used to be exported while reading both maps without the lock,
// under a type doc that promised every method was thread-safe; they are now
// unexported helpers that require s.mu held.
func TestServiceExportsNoUnlockedAccessors(t *testing.T) {
	st := reflect.TypeFor[*Service]()
	for _, name := range []string{"GetBook", "OrderCount"} {
		if _, ok := st.MethodByName(name); ok {
			t.Errorf("(*Service).%s is exported but reads the order maps without s.mu", name)
		}
	}
}
