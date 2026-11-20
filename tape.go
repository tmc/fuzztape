package fuzztape

import (
	"encoding/binary"
	"math"

	"github.com/tmc/fuzztape/internal/tapecodec"
)

// A Tape consumes a fuzz input as a sequence of typed decisions.
// The zero Tape is empty and yields zero values forever.
type Tape struct {
	data []byte
	pos  int

	// over records that a read ran off the end of the input and was
	// served a zero. It distinguishes a sequence that ended because the
	// tape ended from one that ended on its own terms, which callers
	// splicing tapes together need in order to know whether appending
	// bytes would start a new operation or feed the last one.
	over bool

	// log, when non-nil, records every decision decoded from the tape.
	// Decoding is identical with it set or not; see choiceLog.
	log *choiceLog

	// splits, when non-nil, records byte offsets opened by Span so the
	// byte shrinker can delete whole spans as well as whole ops.
	splits *[]int
}

// Span groups the tape choices drawn during fn under label name and
// records the span's starting byte offset for shrinking.
//
// Hand-written [Gen] functions, nested stateful loops, and composite
// generators can wrap each step or element in Span so the choice and
// byte shrinkers can delete whole unnecessary or rejected chunks.
func (t *Tape) Span(name string, fn func()) {
	if t.splits != nil {
		pos := t.Pos()
		if len(*t.splits) == 0 || (*t.splits)[len(*t.splits)-1] != pos {
			*t.splits = append(*t.splits, pos)
		}
	}
	d := t.depth()
	t.startSpan(name)
	defer t.closeSpans(d)
	fn()
}

// New returns a Tape reading data.
func New(data []byte) *Tape {
	return &Tape{data: data}
}

// Done reports whether the input is exhausted. Further reads succeed and
// return zero values.
func (t *Tape) Done() bool {
	return t.pos >= len(t.data)
}

// Pos returns the number of input bytes consumed so far. Reads past
// the end of the input do not advance it.
func (t *Tape) Pos() int {
	return t.pos
}

// overrun reports whether any read has run off the end of the input.
// A tape that has overrun decoded some part of its last operation from
// zeros that are not in the input, so the position it stopped at is not
// a boundary anything can be grafted onto.
func (t *Tape) overrun() bool {
	return t.over
}

// Len returns the length of the input, which bounds the work a
// correctly behaved system under test should do for it.
func (t *Tape) Len() int {
	return len(t.data)
}

// Remaining returns the unread part of the input, for a consumer that
// decodes bytes itself: a subprocess, a C library, a kernel emulator.
// The slice aliases the input and must not be modified. Report what
// the consumer used with [Tape.Advance].
func (t *Tape) Remaining() []byte {
	return t.data[t.pos:]
}

// Advance consumes the next n bytes as though they had been read from
// the tape, so a consumer handed [Tape.Remaining] leaves the tape where
// its own reads would have and the choice shrinker can see and shrink
// the bytes it used. It panics if n is negative.
//
// Overrun rule: advancing past the end (n > len(t.Remaining())) consumes
// what is left and marks the tape as having overrun, as if the consumer
// had read at least one zero byte past the end. A consumer whose own
// byte counter caps at len(t.Remaining()) signals overrun by passing
// len(t.Remaining())+1 (or used+1 when used == len(t.Remaining())).
//
// The consumer must read its bytes front to back, as the tape does,
// for shrinking to work: then deleting or lowering bytes in the logged
// slice simplifies what it decodes.
func (t *Tape) Advance(n int) {
	if n < 0 {
		panic("fuzztape: Advance called with n < 0")
	}
	if n == 0 {
		return
	}
	if t.log == nil {
		if n > len(t.data)-t.pos {
			t.pos = len(t.data)
			t.over = true
			return
		}
		t.pos += n
		return
	}
	off, was := t.begin()
	if n > len(t.data)-t.pos {
		t.pos = len(t.data)
		t.over = true
	} else {
		t.pos += n
	}
	t.end(off, was, rawBytesChoice, uint64(n), uint64(t.pos-off))
}

// Byte returns the next byte, or 0 when the input is exhausted.
func (t *Tape) Byte() byte {
	if t.log == nil {
		return t.next()
	}
	if t.log.bias != nil && !t.log.copying(t) {
		t.log.bias.rewriteCharByte(t)
	}
	off, was := t.begin()
	b := t.next()
	t.end(off, was, byteChoice, 0, uint64(b))
	return b
}

// next returns the next byte, or 0 when the input is exhausted. It is
// the one place the tape advances, and it records no choice: the
// exported reads record the decision they make, once, however many
// bytes it takes.
func (t *Tape) next() byte {
	if t.pos >= len(t.data) {
		t.over = true
		return 0
	}
	b := t.data[t.pos]
	t.pos++
	return b
}

// Bool returns the next boolean decision.
func (t *Tape) Bool() bool {
	if t.log == nil {
		return t.next()&1 == 1
	}
	off, was := t.begin()
	b := t.next()&1 == 1
	v := uint64(0)
	if b {
		v = 1
	}
	t.end(off, was, boolChoice, 0, v)
	return b
}

// Uint64 returns the next 8 bytes as a little-endian integer,
// zero-filled past the end of the input.
func (t *Tape) Uint64() uint64 {
	if t.log == nil {
		return t.uint64()
	}
	if t.log.reuse != nil {
		t.log.reuse.draw(t, uint64Choice, 0)
	}
	off, was := t.begin()
	v := t.uint64()
	t.end(off, was, uint64Choice, 0, v)
	return v
}

func (t *Tape) uint64() uint64 {
	var buf [8]byte
	for i := range buf {
		buf[i] = t.next()
	}
	return binary.LittleEndian.Uint64(buf[:])
}

// IntN returns an integer in [0, n). It panics if n <= 0.
//
// The distribution is deliberately not uniform: one leading selector
// byte occasionally forces a boundary value — 0, 1, n-1, or a power of
// two — because most bugs live at boundaries and uniform bytes rarely
// land there. A zero tape decodes to 0.
//
// The unskewed case reduces eight bytes modulo n, which for an n that
// is not a power of two favors the low end by a factor of at most
// 2⁻⁶⁴ per value. That bias is beneath notice next to the deliberate
// one above it, and removing it would cost a variable number of tape
// bytes per draw, which would break the fixed decoding that shrinking
// depends on.
func (t *Tape) IntN(n int) int {
	if n <= 0 {
		panic("fuzztape: IntN called with n <= 0")
	}
	if t.log == nil {
		return t.intN(n)
	}
	if t.log.bias != nil && !t.log.copying(t) {
		t.log.bias.rewriteIntN(t, n)
	}
	if t.log.reuse != nil && n > 256 {
		t.log.reuse.draw(t, intNChoice, uint64(n))
	}
	off, was := t.begin()
	v := t.intN(n)
	t.end(off, was, intNChoice, uint64(n), uint64(v))
	return v
}

// intN is IntN without the argument check or the record. Its encoding
// is inverted by encodeIntN, which must change with it.
func (t *Tape) intN(n int) int {
	switch t.next() {
	case 0:
		return 0
	case 1:
		return min(1, n-1)
	case 2:
		return n - 1
	case 3:
		return min(prevPow2(n), n-1)
	}
	return int(t.uint64() % uint64(n))
}

// prevPow2 returns the largest power of two strictly less than n, for
// n >= 1. It is computed from the bit length rather than by doubling,
// because doubling past MaxInt/2 overflows to a negative value that
// stays below n forever: a tape byte of 3 against such a bound used to
// spin, and the fuzzing engine reports a spin as a crasher, which is a
// bug in the harness masquerading as one in the system under test.
func prevPow2(n int) int {
	return tapecodec.PrevPow2(n)
}

// Bytes returns a slice of length in [0, max], drawn from the tape and
// zero-filled past the end of the input. It panics if max is negative
// or [math.MaxInt].
func (t *Tape) Bytes(max int) []byte {
	n := lengths("Bytes", max)
	if t.log == nil {
		return t.bytes(n)
	}
	if t.log.reuse != nil {
		t.log.reuse.draw(t, bytesChoice, uint64(max))
	}
	off, was := t.begin()
	out := t.bytes(n)
	t.end(off, was, bytesChoice, uint64(max), uint64(len(out)))
	return out
}

func (t *Tape) bytes(n int) []byte {
	out := make([]byte, t.intN(n))
	for i := range out {
		out[i] = t.next()
	}
	return out
}

// lengths returns max+1, the exclusive bound for a length drawn in
// [0, max]. It panics on a max that cannot have one, so that every
// generator taking a maximum length rejects the same arguments with the
// same message: a negative bound is a caller's arithmetic gone wrong,
// and silently clamping it to zero turns that into a generator that
// quietly yields nothing forever.
func lengths(who string, max int) int {
	if max < 0 {
		panic("fuzztape: " + who + " called with a negative max")
	}
	if max == math.MaxInt {
		panic("fuzztape: " + who + " called with max = MaxInt")
	}
	return max + 1
}

// Pick returns one of opts, chosen by t: a [*Tape], or a [*T] directly.
// It panics if opts is empty. A zero tape picks opts[0].
//
// The type parameter is named V rather than the conventional T because
// this package has a type named [T].
func Pick[V any](t interface{ IntN(n int) int }, opts []V) V {
	if len(opts) == 0 {
		panic("fuzztape: Pick called with no options")
	}
	return opts[t.IntN(len(opts))]
}
