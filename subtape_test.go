package fuzztape

import (
	"bytes"
	"slices"
	"testing"
)

func TestTapeAdvance(t *testing.T) {
	for _, tt := range []struct {
		name     string
		len      int
		read     int // bytes read with Byte first
		advance  int
		wantPos  int
		wantRest int
		wantOver bool
	}{
		{"none", 4, 0, 0, 0, 4, false},
		{"some", 4, 1, 2, 3, 1, false},
		{"exact", 4, 1, 3, 4, 0, false},
		{"past", 4, 1, 4, 4, 0, true},
		{"empty", 0, 0, 1, 0, 0, true},
		{"emptyZero", 0, 0, 0, 0, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tp := New(make([]byte, tt.len))
			for range tt.read {
				tp.Byte()
			}
			tp.Advance(tt.advance)
			if tp.Pos() != tt.wantPos || len(tp.Remaining()) != tt.wantRest || tp.overrun() != tt.wantOver {
				t.Fatalf("Pos, len(Remaining), overrun = %d, %d, %v; want %d, %d, %v",
					tp.Pos(), len(tp.Remaining()), tp.overrun(), tt.wantPos, tt.wantRest, tt.wantOver)
			}
		})
	}
}

func TestTapeRemaining(t *testing.T) {
	tp := New([]byte{1, 2, 3})
	tp.Byte()
	if got := tp.Remaining(); !bytes.Equal(got, []byte{2, 3}) {
		t.Fatalf("Remaining = %v, want [2 3]", got)
	}
	tp.Advance(1)
	if b := tp.Byte(); b != 3 {
		t.Fatalf("Byte after Advance(1) = %d, want 3", b)
	}
}

func TestTapeAdvancePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Advance(-1) did not panic")
		}
	}()
	New(nil).Advance(-1)
}

// TestMachineSplitsAdvance checks that an op handing its bytes to a
// foreign consumer through Remaining and Advance splits the tape
// exactly where the same op reading them with Byte does, including
// when the tape runs out inside the op.
func TestMachineSplitsAdvance(t *testing.T) {
	// Each op takes a length byte n%4, then n payload bytes.
	byByte := func(t *T, c *counter) {
		for range t.Byte() % 4 {
			t.Byte()
		}
		c.n++
	}
	byAdvance := func(t *T, c *counter) {
		n := int(t.Byte() % 4)
		used := min(n, len(t.Remaining())) // a consumer stops at the end of its input
		t.Advance(used)
		if used < n {
			t.Advance(1) // and reports that it wanted more
		}
		c.n++
	}
	machine := func(apply func(*T, *counter)) Machine[*counter] {
		return Machine[*counter]{
			Init: func(*T) *counter { return new(counter) },
			Ops:  []Op[*counter]{{Name: "op", Apply: apply}},
		}
	}
	a, b := machine(byByte), machine(byAdvance)
	for _, data := range [][]byte{
		nil,
		{0, 0, 0},
		{0, 3, 9, 9, 9, 0, 1, 9},
		{0, 2, 9},    // truncated inside the payload
		{0, 1, 9, 0}, // truncated after the selector
		bytes.Repeat([]byte{0, 3, 7, 7, 7}, 6),
	} {
		ra, rb := a.Exec(data), b.Exec(data)
		if ra.Failure != nil || rb.Failure != nil {
			t.Fatalf("Exec(%v) failed: %v with Byte, %v with Advance", data, ra.Failure, rb.Failure)
		}
		want, got := ra.Splits, rb.Splits
		if !slices.Equal(got, want) {
			t.Errorf("Exec(%v).Splits = %v with Advance, %v with Byte", data, got, want)
		}
	}
}
