package fuzztape

import (
	"slices"
	"testing"
)

// A nested cut in the first op must not displace the start of
// the failing op. Its own argument is not a deletion candidate.
func TestSpanCutsBeforeFailure(t *testing.T) {
	m := Machine[int]{
		Init: func(*T) int { return 0 },
		Ops: []Op[int]{{Name: "step", Apply: func(t *T, _ int) {
			t.Span("arg", func() {
				if t.Byte() == 8 {
					t.Fatalf("eight")
				}
			})
		}}},
	}
	var cuts []int
	r := m.exec1([]byte{0, 7, 0, 8}, &cuts, nil)
	if r.Failure == nil || r.Failure.Op != 1 {
		t.Fatalf("failure = %v, want op 1", r.Failure)
	}
	if want := []int{0, 1, 2}; !slices.Equal(cuts, want) {
		t.Errorf("shrink cuts = %v, want %v", cuts, want)
	}
}
