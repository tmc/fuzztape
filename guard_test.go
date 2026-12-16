package fuzztape

import (
	"strconv"
	"strings"
	"testing"
)

func TestPickEmptyPanics(t *testing.T) {
	defer func() {
		r := recover()
		if r != "fuzztape: Pick called with no options" {
			t.Fatalf("panic = %v, want %q", r, "fuzztape: Pick called with no options")
		}
	}()
	Pick(New([]byte{1}), []int(nil))
}

func TestValidateNegativeWeight(t *testing.T) {
	for _, tt := range []struct {
		name string
		want string
	}{
		{"bad", `Op "bad" has negative Weight -1`},
		{"", "Op[0] has negative Weight -1"},
	} {
		m := Machine[int]{
			Init: func(*T) int { return 0 },
			Ops:  []Op[int]{{Name: tt.name, Weight: -1, Apply: func(*T, int) {}}},
		}
		if err := m.validate(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("validate() = %v, want %q", err, tt.want)
		}
	}
}

// TestRecordedOpArgsInAppliedAndDrawReport checks that the op sequence
// a failing input logs, and its draws report, show what a recorded op
// was called with.
func TestRecordedOpArgsInAppliedAndDrawReport(t *testing.T) {
	m := Machine[*int]{
		Init:   func(*T) *int { return new(int) },
		MaxOps: 2,
		Ops: []Op[*int]{
			NewRecordedOp("add", IntRange(1, 5), strconv.Itoa, func(_ *T, s *int, v int) {
				*s += v
			}),
		},
	}
	data := []byte{0, 1, 0, 2}
	var applied []string
	m.runOps(t, data, &applied, nil, nil, nil)
	if len(applied) == 0 || !strings.HasPrefix(applied[0], "add(") {
		t.Errorf("op sequence = %q, want add(<arg>) first", applied)
	}
	if rep, _ := m.draws(t, data); !strings.Contains(rep, "op 0 add(") {
		t.Errorf("draws report missing recorded args:\n%s", rep)
	}
}
