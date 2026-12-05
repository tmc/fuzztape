package sched_test

import (
	"bytes"
	"os"
	"runtime/trace"
	"strings"
	"testing"

	"github.com/tmc/fuzztape/sched"
)

// TestExploreStopsAfterFailure checks that Explore runs no further
// schedule once one has failed.
func TestExploreStopsAfterFailure(t *testing.T) {
	out, err := child(t, "^TestExploreStopsAfterFailureChild$")
	if err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	if n := strings.Count(out, "start called"); n != 1 {
		t.Errorf("start ran %d times after failure, want 1; output:\n%s", n, out)
	}
}

func TestExploreStopsAfterFailureChild(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") != "1" {
		t.Skip("run by TestExploreStopsAfterFailure")
	}
	sched.Explore(t, nil, func(t *testing.T, s *sched.Scheduler) func() {
		t.Log("start called")
		s.Go("a", func() { s.Yield() })
		s.Go("b", func() { s.Yield() })
		return func() { t.Fatalf("boom") }
	})
}

// TestExploreRunawayYield checks that a worker yielding forever fails
// instead of hanging.
func TestExploreRunawayYield(t *testing.T) {
	out, err := child(t, "^TestExploreRunawayYieldChild$")
	if err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	if !strings.Contains(out, "still scheduling") {
		t.Errorf("output missing step-limit message:\n%s", out)
	}
}

func TestExploreRunawayYieldChild(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") != "1" {
		t.Skip("run by TestExploreRunawayYield")
	}
	sched.Explore(t, nil, func(t *testing.T, s *sched.Scheduler) func() {
		s.Go("spin", func() {
			for {
				s.Yield()
			}
		})
		return nil
	})
}

// TestTraceRegions checks that each release is a trace region named
// for the segment it starts.
func TestTraceRegions(t *testing.T) {
	var buf bytes.Buffer
	if err := trace.Start(&buf); err != nil {
		t.Skipf("tracing unavailable: %v", err)
	}
	n := sched.Explore(t, nil, func(t *testing.T, s *sched.Scheduler) func() {
		s.Go("alpha", func() {})
		s.Go("bravo", func() { s.YieldAt("bravo-write") })
		return nil
	})
	trace.Stop()
	if n != 3 {
		t.Errorf("Explore = %d schedules, want 3", n)
	}
	for _, label := range []string{"sched.release/alpha", "sched.release/bravo", "sched.release/bravo-write"} {
		if !bytes.Contains(buf.Bytes(), []byte(label)) {
			t.Errorf("trace has no region %q", label)
		}
	}
}
