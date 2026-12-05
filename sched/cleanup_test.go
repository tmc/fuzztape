package sched_test

import (
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/sched"
)

// TestCleanupDoesNotReadTape checks that the drain registered by New
// releases in spawn order without drawing from the tape.
func TestCleanupDoesNotReadTape(t *testing.T) {
	var order []string
	synctest.Test(t, func(t *testing.T) {
		// Byte 1 would select the second of two parked workers if the tape were read.
		ft := fuzztape.NewT(t, []byte{1, 1, 1, 1})
		s := sched.New(ft)
		s.Go("a", func() { order = append(order, "a"); s.Yield(); order = append(order, "a2") })
		s.Go("b", func() { order = append(order, "b") })
	})
	if want := []string{"a", "a2", "b"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

// TestCleanupStopsChoiceLogOnFatalf checks that cleanup after Fatalf
// does not draw from the tape and pollute the recorded choice log.
func TestCleanupStopsChoiceLogOnFatalf(t *testing.T) {
	out, err := child(t, "^TestCleanupStopsChoiceLogOnFatalfChild$")
	if err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	if !strings.Contains(out, "boom") {
		t.Errorf("output missing boom:\n%s", out)
	}
	if strings.Contains(out, "sched.go") {
		t.Errorf("cleanup polluted failure draw report with sched.go:\n%s", out)
	}
}

func TestCleanupStopsChoiceLogOnFatalfChild(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") != "1" {
		t.Skip("run by TestCleanupStopsChoiceLogOnFatalf")
	}
	t.Chdir(t.TempDir())
	m := fuzztape.Machine[*sched.Scheduler]{
		Bubble: true,
		Init: func(t *fuzztape.T) *sched.Scheduler {
			s := sched.New(t)
			s.Go("a", func() { s.Yield() })
			s.Go("b", func() { s.Yield() })
			return s
		},
		Ops: []fuzztape.Op[*sched.Scheduler]{
			{Name: "fail", Apply: func(t *fuzztape.T, s *sched.Scheduler) {
				t.Fatalf("boom")
			}},
		},
	}
	m.Run(t, 1)
}
