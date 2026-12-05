package sched_test

import (
	"os"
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
