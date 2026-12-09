package fuzztape

import (
	"strings"
	"testing"
)

func TestDrawsIncludesShrunkNotesAndSourceLine(t *testing.T) {
	m := Machine[struct{}]{
		Init: func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{
			{Name: "check", Apply: func(ft *T, _ struct{}) {
				v := ft.IntN(100)
				ft.Logf("drew value=%d", v)
				if v >= 10 {
					ft.Fatalf("too big: %d", v)
				}
			}},
		},
		MaxOps: 1,
	}
	// Byte 0 selects op 0, byte 2 selects boundary 99 for IntN(100).
	report, _ := m.draws(t, []byte{0, 2})
	if !strings.Contains(report, "notes:") || !strings.Contains(report, "drew value=99") {
		t.Errorf("draws report missing shrunk Logf note:\n%s", report)
	}
	if !strings.Contains(report, "| v := ft.IntN(100)") {
		t.Errorf("draws report missing source-line peek:\n%s", report)
	}
}
