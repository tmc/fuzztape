package fuzztape

import (
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// A Gen decodes a value of type V from a tape. A generator is a plain
// function: composite generators are written as func literals calling
// other generators, and every Gen bottoms out in Tape reads, so the
// tape's decoding and shrinking properties hold for generated values
// automatically.
//
// The type parameter is named V rather than the conventional T because
// this package has a type named [T].
type Gen[V any] func(*Tape) V

// Const returns a generator that always yields v.
func Const[V any](v V) Gen[V] {
	return func(*Tape) V { return v }
}

// IntRange returns a generator of integers in [lo, hi]. A zero tape
// yields 0 when lo <= 0 <= hi, or the bound nearer zero otherwise,
// which is also where shrinking moves.
//
// It panics if hi < lo, or if the range holds more than [math.MaxInt]
// values — [Tape.IntN] draws from a count, and a range that wide has no
// representable one. Computing hi-lo+1 anyway would overflow to zero or
// a negative number and panic inside IntN, blaming the draw for the
// caller's arithmetic.
func IntRange(lo, hi int) Gen[int] {
	if hi < lo {
		panic("fuzztape: IntRange called with hi < lo")
	}
	if uint64(hi)-uint64(lo) >= math.MaxInt {
		panic("fuzztape: IntRange called with a range wider than MaxInt values")
	}
	if lo >= 0 {
		n := hi - lo + 1
		return func(t *Tape) int { return lo + t.IntN(n) }
	}
	if hi <= 0 {
		n := hi - lo + 1
		return func(t *Tape) int { return hi - t.IntN(n) }
	}
	return func(t *Tape) int {
		if t.Bool() {
			return -1 - t.IntN(-lo)
		}
		return t.IntN(hi + 1)
	}
}

// OneOf returns a generator that defers to one of gens.
// It panics if gens is empty.
func OneOf[V any](gens ...Gen[V]) Gen[V] {
	if len(gens) == 0 {
		panic("fuzztape: OneOf called with no generators")
	}
	return func(t *Tape) V {
		t.startSpan("OneOf")
		v := gens[t.IntN(len(gens))](t)
		t.endSpan()
		return v
	}
}

// Map returns a generator that yields f applied to g's values.
func Map[A, B any](g Gen[A], f func(A) B) Gen[B] {
	return func(t *Tape) B {
		t.startSpan("Map")
		v := g(t)
		t.endSpan()
		return f(v)
	}
}

// Or returns a generator that defers to g or one of alts.
// It is OneOf as a method, for left-to-right composition.
func (g Gen[V]) Or(alts ...Gen[V]) Gen[V] {
	return OneOf(append([]Gen[V]{g}, alts...)...)
}

// SliceOf returns a generator of slices of up to max values of g.
// It panics if max is negative or [math.MaxInt].
func SliceOf[V any](g Gen[V], max int) Gen[[]V] {
	n := lengths("SliceOf", max)
	return func(t *Tape) []V {
		t.startSpan("SliceOf")
		out := make([]V, t.IntN(n))
		for i := range out {
			t.startSpan("elem")
			out[i] = g(t)
			t.endSpan()
		}
		t.endSpan()
		return out
	}
}

// Weighted returns a generator of opts, selecting opts[i] with
// frequency proportional to weights[i]. It panics unless opts and
// weights have the same non-zero length, every weight is non-negative,
// at least one is positive, and they sum within int. A zero tape yields
// the first option with a positive weight.
func Weighted[V any](opts []V, weights []int) Gen[V] {
	if len(opts) == 0 {
		panic("fuzztape: Weighted called with no options")
	}
	if len(opts) != len(weights) {
		panic("fuzztape: Weighted called with mismatched options and weights")
	}
	total := 0
	for _, w := range weights {
		if w < 0 {
			panic("fuzztape: Weighted called with a negative weight")
		}
		if total > math.MaxInt-w {
			panic("fuzztape: Weighted called with weights summing past int")
		}
		total += w
	}
	if total == 0 {
		panic("fuzztape: Weighted called with all-zero weights")
	}
	opts = slices.Clone(opts)
	weights = slices.Clone(weights)
	return func(t *Tape) V {
		n := t.IntN(total)
		for i, w := range weights {
			if n -= w; n < 0 {
				return opts[i]
			}
		}
		return opts[len(opts)-1]
	}
}

// Float64 returns a generator of float64 values, skewed like [Tape.IntN]
// toward the values that break arithmetic: zero, negative zero, both
// infinities, NaN, the subnormal boundary, and the largest magnitudes.
// A zero tape yields 0.
//
// The unskewed case draws a uniform bit pattern, so NaN payloads and
// subnormals occur naturally as well.
func Float64() Gen[float64] {
	return func(t *Tape) float64 {
		switch t.Byte() {
		case 0:
			return 0
		case 1:
			return 1
		case 2:
			return -1
		case 3:
			return math.Copysign(0, -1)
		case 4:
			return math.Inf(1)
		case 5:
			return math.Inf(-1)
		case 6:
			return math.NaN()
		case 7:
			return math.SmallestNonzeroFloat64
		case 8:
			return math.MaxFloat64
		case 9:
			return -math.MaxFloat64
		}
		return math.Float64frombits(t.Uint64())
	}
}

// Float32 returns a generator of float32 values, skewed as [Float64] is.
// A zero tape yields 0.
func Float32() Gen[float32] {
	return func(t *Tape) float32 {
		switch t.Byte() {
		case 0:
			return 0
		case 1:
			return 1
		case 2:
			return -1
		case 3:
			return float32(math.Copysign(0, -1))
		case 4:
			return float32(math.Inf(1))
		case 5:
			return float32(math.Inf(-1))
		case 6:
			return float32(math.NaN())
		case 7:
			return math.SmallestNonzeroFloat32
		case 8:
			return math.MaxFloat32
		case 9:
			return -math.MaxFloat32
		}
		return math.Float32frombits(uint32(t.Uint64()))
	}
}

// StringASCII returns a generator of printable-ASCII strings of length
// in [0, max]. A zero tape yields "". It panics if max is negative or
// [math.MaxInt].
func StringASCII(max int) Gen[string] {
	n := lengths("StringASCII", max)
	return func(t *Tape) string {
		t.startSpan("StringASCII")
		b := make([]byte, t.IntN(n))
		for i := range b {
			t.startSpan("char")
			b[i] = ' ' + t.Byte()%('~'-' '+1)
			t.endSpan()
		}
		t.endSpan()
		return string(b)
	}
}

// StringUTF8 returns a generator of valid UTF-8 strings of up to max
// runes, skewed toward the runes that break text handling: NUL, the
// ASCII and multi-byte boundaries, a combining mark, the replacement
// character, and the largest legal rune. A zero tape yields "".
//
// Every string it produces is valid UTF-8 by construction. To generate
// invalid encodings — a lone surrogate, a truncated sequence, an
// overlong form — draw raw bytes with [Tape.Bytes] instead; a generator
// that returns a string cannot represent them.
//
// It panics if max is negative or [math.MaxInt].
func StringUTF8(max int) Gen[string] {
	n := lengths("StringUTF8", max)
	return func(t *Tape) string {
		t.startSpan("StringUTF8")
		var b strings.Builder
		for range t.IntN(n) {
			t.startSpan("rune")
			b.WriteRune(utf8Rune(t))
			t.endSpan()
		}
		t.endSpan()
		return b.String()
	}
}

// utf8Rune draws one legal rune, skewed toward encoding boundaries.
func utf8Rune(t *Tape) rune {
	switch t.Byte() {
	case 0:
		return 'a'
	case 1:
		return 0 // NUL
	case 2:
		return 0x7f // last 1-byte rune
	case 3:
		return 0x80 // first 2-byte rune
	case 4:
		return 0x7ff // last 2-byte rune
	case 5:
		return 0x800 // first 3-byte rune
	case 6:
		return 0x0301 // combining acute accent
	case 7:
		return utf8.RuneError
	case 8:
		return 0xffff // last 3-byte rune
	case 9:
		return 0x10000 // first 4-byte rune
	case 10:
		return utf8.MaxRune
	}
	// Surrogates are not legal runes; WriteRune would silently
	// substitute RuneError, so skip the range explicitly.
	r := rune(t.Uint64() % (utf8.MaxRune + 1 - (0xe000 - 0xd800)))
	if r >= 0xd800 {
		r += 0xe000 - 0xd800
	}
	return r
}

// Duration returns a generator of durations in [lo, hi]. It panics if
// hi < lo or if the span exceeds the range of int. A zero tape yields
// lo.
//
// Under [Machine.Bubble] a drawn duration costs no real time, which is
// what makes timeout and retry paths cheap to explore.
func Duration(lo, hi time.Duration) Gen[time.Duration] {
	if hi < lo {
		panic("fuzztape: Duration called with hi < lo")
	}
	span := uint64(hi - lo)
	if span >= math.MaxInt {
		panic("fuzztape: Duration called with a span exceeding int")
	}
	return func(t *Tape) time.Duration {
		return lo + time.Duration(t.IntN(int(span)+1))
	}
}

// Int8 returns a generator of int8 values skewed toward the boundaries
// of fixed-width arithmetic. It draws as [Int64] does, at 8 bits.
func Int8() Gen[int8] {
	return func(t *Tape) int8 { return int8(fixed(t, 8, true)) }
}

// Int16 returns a generator of int16 values skewed toward the boundaries
// of fixed-width arithmetic. It draws as [Int64] does, at 16 bits.
func Int16() Gen[int16] {
	return func(t *Tape) int16 { return int16(fixed(t, 16, true)) }
}

// Int32 returns a generator of int32 values skewed toward the boundaries
// of fixed-width arithmetic. It draws as [Int64] does, at 32 bits.
func Int32() Gen[int32] {
	return func(t *Tape) int32 { return int32(fixed(t, 32, true)) }
}

// Int64 returns a generator of int64 values skewed toward the boundaries
// of fixed-width arithmetic: 0, ±1, [math.MinInt64] and [math.MaxInt64]
// and their inner neighbors, the bit width and its neighbors (63, 64,
// 65 — the shift counts where languages disagree), and powers of two,
// positive and negative, with their ±1 neighbors. A zero tape yields 0.
//
// One selector byte and one uint64 value are always drawn so every
// branch has the same choice count, letting the choice shrinker move
// from boundary buckets into the direct value buckets and binary-search
// toward zero. Six buckets in sixteen hold direct values (split evenly
// between non-negative and negative for signed types), and the other
// ten hold boundaries: 0, 1, -1 (two buckets), MinInt64 (two buckets),
// MaxInt64, MinInt64+1 or MaxInt64-1, the width family, and powers of
// two. -1 and MinInt64 get double weight because the one division that
// overflows needs both at once: the ordered pair (MinInt64, -1) comes
// up about once in 64 pairs.
//
// The fixed-width generators consume only their own bytes, so adding
// them changed how no other generator decodes.
func Int64() Gen[int64] {
	return func(t *Tape) int64 { return int64(fixed(t, 64, true)) }
}

// Uint8 returns a generator of uint8 values skewed toward the boundaries
// of fixed-width arithmetic. It draws as [Uint64] does, at 8 bits.
func Uint8() Gen[uint8] {
	return func(t *Tape) uint8 { return uint8(fixed(t, 8, false)) }
}

// Uint16 returns a generator of uint16 values skewed toward the
// boundaries of fixed-width arithmetic. It draws as [Uint64] does, at
// 16 bits.
func Uint16() Gen[uint16] {
	return func(t *Tape) uint16 { return uint16(fixed(t, 16, false)) }
}

// Uint32 returns a generator of uint32 values skewed toward the
// boundaries of fixed-width arithmetic. It draws as [Uint64] does, at
// 32 bits.
func Uint32() Gen[uint32] {
	return func(t *Tape) uint32 { return uint32(fixed(t, 32, false)) }
}

// Uint64 returns a generator of uint64 values skewed as [Int64] is,
// toward 0, 1, [math.MaxUint64] and its neighbor, the signed boundaries
// 1<<63 and 1<<63-1, the bit width and its neighbors, and powers of two
// with their ±1 neighbors. A zero tape yields 0. It is distinct from
// [Tape.Uint64], which reads 8 bytes with no skew.
func Uint64() Gen[uint64] {
	return func(t *Tape) uint64 { return fixed(t, 64, false) }
}

// fixed draws the bit pattern of a bits-wide integer, as documented at
// [Int64]. Every branch draws exactly two choices (selector byte and
// uint64 payload), with direct-magnitude buckets first so the choice
// shrinker moves failures toward zero rather than stopping at MaxInt.
func fixed(t *Tape, bits int, signed bool) uint64 {
	mask := uint64(math.MaxUint64) >> (64 - bits)
	top := uint64(1) << (bits - 1) // MinInt's pattern
	b := t.Byte()
	raw := t.Uint64()
	v := b & 15 // chooses within a bucket
	var u uint64
	switch b >> 4 {
	case 0, 1, 2:
		if signed {
			u = raw & (top - 1) // [0, MaxInt]
		} else {
			u = raw & mask
		}
	case 3, 4, 5:
		if signed {
			u = -(raw & (top - 1)) - 1 // [-1, MinInt]
		} else {
			u = raw & mask
		}
	case 6:
		u = 0
	case 7:
		u = 1
	case 8, 9:
		u = mask // -1, or MaxUint
	case 10, 11:
		u = top // MinInt, or MaxInt+1
	case 12:
		u = top - 1 // MaxInt
	case 13:
		if signed {
			u = []uint64{top + 1, top - 2}[v%2] // MinInt+1, MaxInt-1
		} else {
			u = []uint64{mask - 1, 2}[v%2]
		}
	case 14:
		u = uint64(bits) - 1 + uint64(v%3) // width-1, width, width+1
	case 15:
		p := uint64(1) << (raw % uint64(bits))
		n := 3
		if signed {
			n = 6
		}
		u = []uint64{p, p - 1, p + 1, -p, -p + 1, -p - 1}[int(v)%n]
	}
	return u & mask
}
