// Package steer guides a fuzztape search with proposed inputs.
// It is experimental and may change or be removed.
package steer

import (
	"encoding/binary"
	"math"
	"slices"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/internal/steering"
	"github.com/tmc/fuzztape/internal/tapecodec"
)

// Propose returns candidate tapes for a passing search case.
// Run may discard candidates. Do not modify them after returning.
type Propose func(Input) [][]byte

// Run calls [fuzztape.Machine.Run] on a copy of m. After each passing
// search case, propose may return inputs to mix with the usual cases.
// Replay and shrinking use the saved bytes without calling propose.
// A nil propose gives the usual search.
func Run[S any](t *testing.T, m fuzztape.Machine[S], iters int, propose Propose) {
	t.Helper()
	if propose != nil {
		steering.Set(&m, func(data []byte, reads []steering.Draw, fresh bool) [][]byte {
			draws := make([]Draw, len(reads))
			for i, r := range reads {
				draws[i] = Draw(r)
			}
			return propose(Input{Data: data, Draws: draws, New: fresh})
		})
	}
	m.Run(t, iters)
}

// Draw describes a single tape read.
type Draw struct {
	// Kind names the read, one of "byte", "bool", "intN", "uint64", "bytes" or "advance".
	// An "advance" read cannot be patched.
	Kind string

	// Bound is n for "intN", max for "bytes", and zero otherwise.
	Bound uint64

	// Value is the decoded value. For "bytes", it is the length.
	Value uint64

	// Off is the byte offset of the read in the input.
	Off int

	// Len is the number of input bytes consumed, excluding any
	// zeros supplied after the end of the input.
	Len int

	// Label names the innermost span, such as an op or generator.
	// The read that selects an op has an empty label.
	Label string
}

// Input describes a passing search case offered to [Run]'s proposal function.
type Input struct {
	// Data is the input. It must not be modified or retained.
	Data []byte

	// Draws holds the reads the input decoded, in order.
	Draws []Draw

	// New reports whether the input reached coverage no earlier input
	// did — an edge, a statement, or a [fuzztape.T.Feature] — and was kept.
	New bool
}

// Patch returns a copy of in.Data in which read i decodes to v, and
// reports whether there is one. Every other read keeps its bytes; the
// ones after read i move if v's encoding is longer or shorter than the
// old one. For a "bytes" read v is the length, and the contents are
// zero; see [Input.PatchBytes]. Patch fails when v is out of the read's
// range or the read ran past the end of the input.
//
// A patch changes the bytes one read decodes, not what the reads after
// it mean: if the patched value selects an op or a length, the reads
// after it may decode as different calls than before.
func (in Input) Patch(i int, v uint64) ([]byte, bool) {
	if i < 0 || i >= len(in.Draws) {
		return nil, false
	}
	d := in.Draws[i]
	if d.Off < 0 || d.Len <= 0 || d.Off > len(in.Data)-d.Len {
		return nil, false
	}
	old := in.Data[d.Off : d.Off+d.Len]
	var enc []byte
	switch d.Kind {
	case "byte", "bool":
		if d.Len != 1 || v > 255 || d.Kind == "bool" && v > 1 {
			return nil, false
		}
		enc = []byte{byte(v)}
	case "uint64":
		if d.Len != 8 {
			return nil, false
		}
		enc = binary.LittleEndian.AppendUint64(nil, v)
	case "intN", "bytes":
		n := d.Bound
		if d.Kind == "bytes" {
			if n >= math.MaxInt {
				return nil, false
			}
			n++
		}
		if n == 0 || n > math.MaxInt || v >= n {
			return nil, false
		}
		// A selector at or above four consumes eight additional bytes.
		size := 1
		if old[0] >= 4 {
			size = 9
		}
		if size > len(old) {
			return nil, false
		}
		if d.Kind == "bytes" {
			if fuzztape.New(old).IntN(int(n)) != len(old)-size {
				return nil, false
			}
		} else if size != len(old) {
			return nil, false
		}
		enc, _ = tapecodec.EncodeIntN(nil, n, v)
		if d.Kind == "bytes" {
			enc = append(enc, make([]byte, v)...)
		}
	default:
		return nil, false
	}
	return slices.Concat(in.Data[:d.Off], enc, in.Data[d.Off+d.Len:]), true
}

// PatchBytes replaces the contents of a bytes draw. It fails if b exceeds
// the draw's bound or the input did not supply the whole draw.
func (in Input) PatchBytes(i int, b []byte) ([]byte, bool) {
	if i < 0 || i >= len(in.Draws) || in.Draws[i].Kind != "bytes" {
		return nil, false
	}
	p, ok := in.Patch(i, uint64(len(b)))
	if !ok {
		return nil, false
	}
	d := in.Draws[i]
	end := len(p) - (len(in.Data) - d.Off - d.Len)
	copy(p[end-len(b):end], b)
	return p, true
}
