package main

import (
	"math"

	"github.com/mmokit/mmokit"
)

// catTint is TintSystem's log category. Off by default; enable it with
// `on tint` at the console.
const catTint = "tint"

// TintSystem sweeps every entity's Tint around the colour wheel in unison,
// so the circles on the client visibly cycle hue.
//
// The phase comes from the cluster-coherent clock (Stage.ClusterTimeMs), not
// a cell-local tick counter, so every cell computes the same colour on the
// same tick: an entity crossing a cell boundary keeps a continuous hue, and
// the system holds no per-entity state to transfer.
type TintSystem struct {
	mmokit.SystemBase

	// Rate is a runtime tunable: radians of hue per second (2π is one full
	// trip around the wheel). Change it live with `tune set Tint rate 8` or
	// the admin /tunables sliders.
	Rate float32 `tune:"default=4,min=0.4,max=40,step=0.4"`

	tints mmokit.Query[tintBundle]

	loggedRate float32
}

type tintBundle struct {
	Tint *Tint
}

func (s *TintSystem) Init() {
	s.Stage().Engine().Log.RegisterCategories(catTint)
	s.Stage().Engine().Log.Log(catTint, "tint: cell %s animating entity colour from cluster time", s.Stage().Cell())
}

func (s *TintSystem) Update(dt float32) {
	if s.Rate != s.loggedRate {
		s.Stage().Engine().Log.Log(catTint, "tint: cell %s rate now %.2f rad/s", s.Stage().Cell(), s.Rate)
		s.loggedRate = s.Rate
	}
	c := tintAt(s.Stage().ClusterTimeMs(), s.Rate)
	for _, b := range s.tints.Iter {
		*b.Tint = c
	}
}

// tintAt is the colour every entity shows at cluster time nowMs: full
// saturation and value, hue advancing rate radians per second.
func tintAt(nowMs uint64, rate float32) Tint {
	phase := float64(nowMs) / 1000 * float64(rate)
	return hsv(float32(math.Mod(phase/(2*math.Pi), 1)), 1, 1)
}

// hsv converts hue, saturation and value in [0,1] to an 8-bit RGB Tint.
func hsv(h, s, v float32) Tint {
	i := int(h*6) % 6
	f := h*6 - float32(int(h*6))
	p := v * (1 - s)
	q := v * (1 - f*s)
	t := v * (1 - (1-f)*s)
	var r, g, b float32
	switch i {
	case 0:
		r, g, b = v, t, p
	case 1:
		r, g, b = q, v, p
	case 2:
		r, g, b = p, v, t
	case 3:
		r, g, b = p, q, v
	case 4:
		r, g, b = t, p, v
	default:
		r, g, b = v, p, q
	}
	return Tint{R: uint8(r * 255), G: uint8(g * 255), B: uint8(b * 255)}
}
