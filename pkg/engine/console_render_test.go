package engine

import (
	"reflect"
	"strings"
	"testing"
)

// TestRenderResult_TableNotice: a list result's Notice follows its table, so
// a verb can say why the table is empty instead of printing a bare "(empty)";
// an empty Notice adds nothing.
func TestRenderResult_TableNotice(t *testing.T) {
	type row struct{ Name string }
	type result struct {
		Rows   []row `cmd:"table"`
		Notice string
	}
	out := renderResult(result{Notice: "recording is off"})
	if !strings.Contains(out, "(empty)") || !strings.HasSuffix(out, "  recording is off\n") {
		t.Errorf("render = %q, want the empty table then the notice", out)
	}
	rows := []row{{Name: "a"}}
	if got, want := renderResult(result{Rows: rows}), renderSliceAsTable(reflect.ValueOf(rows)); got != want {
		t.Errorf("render with no notice = %q, want the bare table %q", got, want)
	}
}
