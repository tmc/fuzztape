package gen

import (
	"math"
	"math/rand"
	"testing"

	"github.com/tmc/fuzztape"
)

func TestFloat64RangeValuesAndBounds(t *testing.T) {
	zeros := []struct {
		lo, hi, want float64
	}{
		{0.5, 3, 1},
		{-3, -0.5, -1},
		{-2.5, 7, 0},
		{1e300, math.MaxFloat64, 1e300},
		{0.25, 0.75, 0.25},
	}
	for _, tc := range zeros {
		if got := Float64Range(tc.lo, tc.hi)(fuzztape.New(nil)); got != tc.want {
			t.Errorf("Float64Range(%g, %g) zero tape = %g, want %g", tc.lo, tc.hi, got, tc.want)
		}
	}

	rng := rand.New(rand.NewSource(1))
	ranges := [][2]float64{
		{0, 1}, {-1, 1}, {1, 2}, {-2, -1}, {-math.MaxFloat64, math.MaxFloat64},
		{0, 0}, {-1e-300, 1e-300}, {5, 5}, {math.Copysign(0, -1), 0},
	}
	for _, r := range ranges {
		g := Float64Range(r[0], r[1])
		for range 2000 {
			d := make([]byte, 24)
			rng.Read(d)
			x := g(fuzztape.New(d))
			if math.IsNaN(x) || math.IsInf(x, 0) {
				t.Fatalf("Float64Range(%g, %g) produced non-finite %v", r[0], r[1], x)
			}
			if x < r[0] || x > r[1] {
				t.Fatalf("Float64Range(%g, %g) produced out-of-range %g", r[0], r[1], x)
			}
		}
	}
}

func TestFloat64RangePanics(t *testing.T) {
	bad := [][2]float64{
		{2, 1},
		{math.NaN(), 1},
		{0, math.NaN()},
		{math.Inf(-1), 1},
		{0, math.Inf(1)},
	}
	for _, b := range bad {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Float64Range(%v, %v) did not panic", b[0], b[1])
				}
			}()
			Float64Range(b[0], b[1])
		}()
	}
}
