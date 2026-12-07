// Package gen provides numeric and Unicode generators for fuzztape.
// It is experimental and may change or be removed.
package gen

import (
	"math"

	"github.com/tmc/fuzztape"
)

// Float64Range returns a generator of finite float64 values in [lo, hi].
// It never yields NaN or an infinity, and may yield -0 when lo < 0. A
// zero tape yields the integer in [lo, hi] nearest zero, or the bound
// nearest zero if there is none, which is also where shrinking moves.
//
// One selector byte decides among three draws, each counting outward
// from the value nearest zero toward lo or hi: a quarter of the time an
// integer, half the time a value uniform on the real line, and a
// quarter of the time a value uniform over representable floats
// (ordered bit patterns), which reaches subnormals and extreme
// exponents. Because every branch draws the same number of choices and
// integers come first, failures that do not need a fraction shrink to
// an integer (for example, x > 1000 shrinks to 1001).
//
// It panics if lo or hi is NaN or infinite, or if hi < lo.
func Float64Range(lo, hi float64) fuzztape.Gen[float64] {
	if math.IsNaN(lo) || math.IsNaN(hi) || math.IsInf(lo, 0) || math.IsInf(hi, 0) {
		panic("gen: Float64Range called with a non-finite bound")
	}
	if hi < lo {
		panic("gen: Float64Range called with hi < lo")
	}
	z := max(lo, min(hi, 0)) // nearest zero
	if z == 0 {
		z = 0 // normalize -0 to +0
	}
	return func(t *fuzztape.Tape) float64 {
		b := t.Byte()
		// Side: toward hi, or toward lo where there is room.
		end, dir := hi, 1.0
		if z > lo && (z == hi || t.Bool()) {
			end, dir = lo, -1
		}
		if b < 64 {
			// An integer, counting outward from the one nearest z.
			a := math.Ceil(z*dir) * dir
			if span := (end - a) * dir; span >= 0 {
				n := int(min(math.Floor(span), 1<<62)) + 1
				return a + dir*float64(t.IntN(n))
			}
		}
		if b < 192 {
			u := float64(t.Uint64()>>11) / (1 << 53) // [0, 1)
			// z is 0 or shares end's sign, so end-z cannot overflow.
			return max(lo, min(hi, z+(end-z)*u))
		}
		// Uniform over the floats between z and end by ordered bit
		// patterns, which grow monotonically with value.
		a, e := orderedBits(z), orderedBits(end)
		if e < a {
			return fromOrdered(a - uint64(t.IntN(int(a-e)+1)))
		}
		return fromOrdered(a + uint64(t.IntN(int(e-a)+1)))
	}
}

// orderedBits maps a float64 to a uint64 that sorts as the float does,
// with -0 and +0 adjacent.
func orderedBits(f float64) uint64 {
	u := math.Float64bits(f)
	if u>>63 == 1 {
		return ^u
	}
	return u | 1<<63
}

func fromOrdered(u uint64) float64 {
	if u>>63 == 1 {
		return math.Float64frombits(u &^ (1 << 63))
	}
	return math.Float64frombits(^u)
}
