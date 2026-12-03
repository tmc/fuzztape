package sched_test

import (
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/tmc/fuzztape/sched"
)

// checkExploration compares both explorers with the outcomes computed by
// hand. Counting calls to start also catches an explorer that reports only
// the successful or distinct schedules in its count.
func checkExploration[S comparable](t *testing.T, exhaustiveCount int, dependent func(a, b string) bool, start func(*sched.Scheduler) func() S, want ...S) int {
	t.Helper()
	expected := make(map[S]bool)
	for _, state := range want {
		expected[state] = true
	}
	run := func(dep func(a, b string) bool) (int, map[S]bool) {
		seen := make(map[S]bool)
		var starts, finishes int
		n := sched.Explore(t, dep, func(t *testing.T, s *sched.Scheduler) func() {
			starts++
			finish := start(s)
			return func() {
				seen[finish()] = true
				finishes++
			}
		})
		if starts != n || finishes != n {
			t.Fatalf("Explore reports %d schedules, started %d and finished %d", n, starts, finishes)
		}
		return n, seen
	}
	full, all := run(nil)
	if full != exhaustiveCount || !maps.Equal(all, expected) {
		t.Fatalf("exhaustive: %d schedules, outcomes %v; want %d, %v", full, all, exhaustiveCount, expected)
	}
	reduced, got := run(dependent)
	if !maps.Equal(got, all) {
		t.Errorf("DPOR outcomes %v, exhaustive %v", got, all)
	}
	t.Logf("schedules: exhaustive %d, DPOR %d", full, reduced)
	return reduced
}

func TestExploreIncrement(t *testing.T) {
	type outcome struct {
		n, other int
		lost     bool
	}
	for _, tc := range []struct {
		name      string
		other     int
		schedules int
	}{
		{"shared", 0, 6},       // 4!/(2!2!)
		{"twoCounters", 1, 90}, // 6!/(2!2!2!)
	} {
		t.Run(tc.name, func(t *testing.T) {
			dependent := func(a, b string) bool {
				if a == "other" || b == "other" {
					return a == b
				}
				return a == "write" || b == "write"
			}
			reduced := checkExploration(t, tc.schedules, dependent, func(s *sched.Scheduler) func() outcome {
				var n, other int
				for range 2 {
					s.Go("read", func() { increment(&n, func() { s.YieldAt("write") }) })
				}
				if tc.other > 0 {
					s.Go("other", func() { increment(&other, s.Yield) })
				}
				return func() outcome { return outcome{n, other, n != 2} }
			}, outcome{1, tc.other, true}, outcome{2, tc.other, false})
			if reduced >= tc.schedules {
				t.Errorf("DPOR ran %d schedules; want fewer than %d", reduced, tc.schedules)
			}
			if tc.name == "twoCounters" && reduced != 4 {
				t.Errorf("DPOR twoCounters ran %d schedules; want 4", reduced)
			}
		})
	}
}

func TestExploreWithdraw(t *testing.T) {
	type outcome struct {
		balance, withdrawn int
		lost               bool
	}
	for _, tc := range []struct {
		name string
		safe bool
	}{
		{"safe", true},
		{"stale", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Either withdrawal by itself leaves too little for the other.
			// The stale implementation can pay both if their reads overlap.
			want := []outcome{{40, 60, false}, {20, 80, false}}
			if !tc.safe {
				want = append(want, outcome{40, 140, true}, outcome{20, 140, true})
			}
			sameAccount := func(a, b string) bool { return a == b }
			checkExploration(t, 6, sameAccount, func(s *sched.Scheduler) func() outcome {
				a := account{sched: s, balance: opening, safe: tc.safe}
				s.Go("withdraw", func() { a.Withdraw(60) })
				s.Go("withdraw", func() { a.Withdraw(80) })
				return func() outcome {
					return outcome{a.balance, a.withdrawn, a.balance != opening-a.withdrawn}
				}
			}, want...)
		})
	}
}

// The failure appears only after reversing the writers. Use a child so
// the check can fail its bubble's testing.T and the parent can verify
// that go test reported the failing schedule.
func TestExploreReportsFailure(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		sched.Explore(t, func(a, b string) bool { return true }, func(t *testing.T, s *sched.Scheduler) func() {
			var x int
			s.Go("first", func() { x = 1 })
			s.Go("second", func() { x = 2 })
			return func() {
				if x == 1 {
					t.Fatalf("x = 1 after [%s]", s)
				}
			}
		})
		return
	}
	out, err := child(t, "^TestExploreReportsFailure$")
	if err == nil || !strings.Contains(out, "x = 1 after [second first]") || strings.Contains(out, "FailNow on a parent test") {
		t.Fatalf("missing failure from the reversed schedule: %v\n%s", err, out)
	}
}

// An unchanged parked operation needs comparing only with the latest
// release. Rechecking its whole history makes this case cubic.
func TestExploreIndependent(t *testing.T) {
	const workers = 200
	calls := 0
	n := sched.Explore(t, func(a, b string) bool {
		calls++
		return false
	}, func(t *testing.T, s *sched.Scheduler) func() {
		for range workers {
			s.Go("worker", func() {})
		}
		return nil
	})
	if n != 1 || calls > workers*(workers-1)/2 {
		t.Fatalf("%d independent workers: %d schedules, %d dependency checks", workers, n, calls)
	}
}
