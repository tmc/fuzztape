package fuzztape

import (
	"bytes"
	"runtime/trace"
	"testing"
)

// TestTraceRegionsEnabled checks that, while tracing, ops and Check run
// in regions with the documented names.
func TestTraceRegionsEnabled(t *testing.T) {
	var buf bytes.Buffer
	if err := trace.Start(&buf); err != nil {
		t.Skipf("trace.Start: %v", err)
	}
	defer trace.Stop()

	m := Machine[*int]{
		Init:   func(*T) *int { return new(int) },
		MaxOps: 4,
		Ops:    []Op[*int]{{Name: "inc", Apply: func(_ *T, n *int) { *n++ }}},
		Check: func(t *T, n *int) {
			if *n < 0 {
				t.Fatalf("negative")
			}
		},
	}
	res := m.Exec([]byte{0, 0, 0})
	trace.Stop()
	if res.Failure != nil {
		t.Fatalf("unexpected failure: %v", res.Failure)
	}
	for _, label := range []string{"fuzztape.op/inc", "fuzztape.check"} {
		if !bytes.Contains(buf.Bytes(), []byte(label)) {
			t.Errorf("trace has no region %q", label)
		}
	}
}
