package game

import (
	"testing"

	pkguniverse "github.com/mmokit/mmokit/pkg/universe"
)

func TestCellID_Format(t *testing.T) {
	tests := []struct {
		coord pkguniverse.CellID
		want  string
	}{
		{pkguniverse.CellID{X: 0, Y: 0}, "cell_0_0"},
		{pkguniverse.CellID{X: 1, Y: 2}, "cell_1_2"},
		{pkguniverse.CellID{X: -1, Y: 0}, "cell_-1_0"},
		{pkguniverse.CellID{X: -3, Y: -7}, "cell_-3_-7"},
	}
	for _, tt := range tests {
		got := string(tt.coord.MeshID())
		if got != tt.want {
			t.Errorf("CellID(%v).MeshID() = %q, want %q", tt.coord, got, tt.want)
		}
	}
}
