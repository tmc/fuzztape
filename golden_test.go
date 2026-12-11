package fuzztape

import (
	"encoding/binary"
	"fmt"
	"hash"
	"hash/fnv"
	"testing"
)

// TestPlainRunGolden pins the cases an unguided Machine.Run draws for a
// fixed seed: a hash of every value every case drew, in order. Any change
// to how a plain build generates, steers or splices cases changes the
// hash, so coverage guidance, which must leave unguided runs alone,
// cannot leak into them unnoticed.
//
// When this fails because the search changed on purpose, record the new
// hashes: a seed names the same cases only within one version.
func TestPlainRunGolden(t *testing.T) {
	if len(edgeCounters()) > 0 || !countersLinked && coverMode() != "" {
		t.Skip("guided build: Run's search follows coverage, so a seed names other cases")
	}
	tests := []struct {
		name string
		seed int64
		m    func(h hash.Hash64) Machine[*int]
		want uint64
	}{
		{"stateful", 12345, goldenStateful, 0xa7589afe91da8d09},
		{"stateful2", 54321, goldenStateful, 0x917cbe1d7651aff4},
		{"target", 12345, goldenTarget, 0xcc10f0aeee24df27},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := *seedFlag
			defer func() { *seedFlag = old }()
			*seedFlag = seedValue{set: true, n: tt.seed}

			h := fnv.New64a()
			m := tt.m(h)
			m.Name = "golden-" + tt.name // no saved corpus to replay
			m.Run(t, 50)
			if got := h.Sum64(); got != tt.want {
				t.Errorf("seed %d: draws hash %#x, want %#x", tt.seed, got, tt.want)
			}
		})
	}
}

// goldenDraw writes v to h, so h hashes every value a case draws.
func goldenDraw(h hash.Hash64, v uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], v)
	h.Write(b[:])
}

func goldenStateful(h hash.Hash64) Machine[*int] {
	return Machine[*int]{
		Init: func(t *T) *int {
			h.Write([]byte("init"))
			return new(int)
		},
		Ops: []Op[*int]{
			{Name: "add", Apply: func(t *T, s *int) {
				v := t.IntN(100)
				goldenDraw(h, uint64(v))
				*s += v
			}},
			{Name: "word", Apply: func(t *T, s *int) {
				b := t.Bytes(8)
				h.Write(b)
				goldenDraw(h, uint64(len(b)))
			}},
			{Name: "flag", Apply: func(t *T, s *int) {
				if t.Bool() {
					goldenDraw(h, 1)
				} else {
					goldenDraw(h, 0)
				}
			}},
			{Name: "wide", Apply: func(t *T, s *int) {
				goldenDraw(h, t.Uint64())
			}},
		},
		Check: func(t *T, s *int) {
			if *s < 0 {
				t.Fatalf("negative %d", *s)
			}
		},
	}
}

func goldenTarget(h hash.Hash64) Machine[*int] {
	m := goldenStateful(h)
	m.Check = func(t *T, s *int) {
		t.Target(float64(*s%997), "mod")
		h.Write([]byte(fmt.Sprint(*s)))
	}
	return m
}
