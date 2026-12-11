// Package tapecodec shares the integer encoding used by shrinking and search.
package tapecodec

import (
	"encoding/binary"
	"math/bits"
)

// EncodeIntN appends the shortest encoding of v as Tape.IntN(n) decodes
// it. A selector byte below 4 stands for a boundary value; any other
// selector is followed by 8 bytes reduced modulo n, so v itself always
// has a 9-byte encoding.
func EncodeIntN(b []byte, n, v uint64) ([]byte, bool) {
	if n == 0 || n > 1<<63-1 || v >= n {
		return nil, false
	}
	m := int(n)
	switch int(v) {
	case 0:
		return append(b, 0), true
	case min(1, m-1):
		return append(b, 1), true
	case m - 1:
		return append(b, 2), true
	case min(PrevPow2(m), m-1):
		return append(b, 3), true
	}
	return binary.LittleEndian.AppendUint64(append(b, 4), v), true
}

// PrevPow2 returns the largest power of two strictly less than n, for
// n >= 1. It is computed from the bit length rather than by doubling,
// because doubling past MaxInt/2 overflows to a negative value that
// stays below n forever: a tape byte of 3 against such a bound used to
// spin, and the fuzzing engine reports a spin as a crasher, which is a
// bug in the harness masquerading as one in the system under test.
func PrevPow2(n int) int {
	if n <= 1 {
		return 1
	}
	return 1 << (bits.Len(uint(n-1)) - 1)
}
