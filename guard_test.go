package fuzztape

import (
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
