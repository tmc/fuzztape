package fuzztape

import (
	"bytes"
	"fmt"
	"testing"
)

// TestAdvanceChoiceShrink verifies that bytes consumed through
// Tape.Remaining + Tape.Advance are logged as a choice and shrunk by the
// choice shrinker (both byte deletion and byte-value minimization).
func TestAdvanceChoiceShrink(t *testing.T) {
	m := Machine[*int]{
		Name: "advance-shrink",
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			{Name: "consume", Apply: func(t *T, _ *int) {
				rem := t.Remaining()
				// Read up to 16 bytes front-to-back like a foreign consumer.
				n := min(len(rem), 16)
				raw := rem[:n]
				t.Advance(n)
				if idx := bytes.IndexByte(raw, 0x42); idx >= 0 {
					t.Fatalf("found marker 0x42 at %d", idx)
				}
			}},
		},
	}

	// Input: op selector 0 (1 byte) + 12 raw bytes with 0x42 buried at index 7
	// and non-zero noise before and after.
	orig := []byte{0, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x99, 0x42, 0x77, 0x88, 0x11, 0x22}
	if r := m.Exec(orig); r.Failure == nil {
		t.Fatalf("expected orig input to fail")
	}

	shrunk, _ := m.shrink(t, orig, m.Exec(orig).Failure, nil)
	if r := m.Exec(shrunk); r.Failure == nil {
		t.Fatalf("shrunk input %x no longer fails", shrunk)
	}
	// Minimal failing input is 2 bytes: op selector (0x00) + marker (0x42).
	want := []byte{0x00, 0x42}
	if !bytes.Equal(shrunk, want) {
		t.Fatalf("shrunk = %x (%d bytes), want %x (%d bytes)", shrunk, len(shrunk), want, len(want))
	}
}

func TestAdvanceOverrunRule(t *testing.T) {
	// Advancing exactly len(Remaining()) exhausts the tape without overrun.
	exact := New([]byte{1, 2, 3})
	exact.log = new(choiceLog)
	exact.Advance(len(exact.Remaining()))
	if !exact.Done() || exact.overrun() {
		t.Fatalf("exact Advance: done=%v overrun=%v, want true, false", exact.Done(), exact.overrun())
	}
	if len(exact.log.choices) != 1 || exact.log.choices[0].kind != rawBytesChoice || exact.log.choices[0].over {
		t.Fatalf("exact Advance logged %+v, want 1 non-overrun rawBytesChoice", exact.log.choices)
	}

	// Advancing len(Remaining())+1 signals overrun in a single Advance call.
	over := New([]byte{1, 2, 3})
	over.log = new(choiceLog)
	over.Advance(len(over.Remaining()) + 1)
	if !over.Done() || !over.overrun() {
		t.Fatalf("overrun Advance: done=%v overrun=%v, want true, true", over.Done(), over.overrun())
	}
	if len(over.log.choices) != 1 || !over.log.choices[0].over {
		t.Fatalf("overrun Advance logged %+v, want 1 overrun rawBytesChoice", over.log.choices)
	}
}

func ExampleTape_Advance() {
	tape := New([]byte{0x10, 0x20, 0x30, 0x40})
	rem := tape.Remaining()
	used := 2 // e.g., reported by a foreign consumer
	tape.Advance(used)
	fmt.Printf("consumed=%x remaining=%x done=%v\n", rem[:used], tape.Remaining(), tape.Done())

	// Signal overrun in one call by advancing past len(Remaining()).
	tape.Advance(len(tape.Remaining()) + 1)
	fmt.Printf("done=%v\n", tape.Done())
	// Output:
	// consumed=1020 remaining=3040 done=false
	// done=true
}
