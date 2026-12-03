package linear_test

import (
	"maps"
	"testing"

	"github.com/tmc/fuzztape/linear"
	"github.com/tmc/fuzztape/sched"
)

func TestExploreRegister(t *testing.T) {
	type outcome struct {
		value, held, other int
		history            string
		linearizable       bool
	}
	for _, tt := range []struct {
		name string
		racy bool
	}{
		{"correct", false},
		{"stale", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := func(dependent func(string, string) bool) (map[outcome]bool, int) {
				seen := make(map[outcome]bool)
				n := sched.Explore(t, dependent, func(t *testing.T, s *sched.Scheduler) func() {
					r := register{sched: s, history: new(linear.History[call, int]), racy: tt.racy}
					other := register{sched: s, history: new(linear.History[call, int])}
					s.Go("cell", func() { r.Write(7) })
					s.Go("cell", r.Read)
					s.Go("other", func() { other.Write(9) })
					return func() {
						_, ok := linear.Check(r.history, 0, step)
						seen[outcome{r.v, r.held, other.v, r.history.String(), ok}] = true
					}
				})
				return seen, n
			}
			want, all := run(nil)
			got, reduced := run(func(a, b string) bool { return a == b })
			if !maps.Equal(got, want) {
				t.Errorf("DPOR outcomes = %v, exhaustive = %v", got, want)
			}
			// The read and two writes take two steps each: 6!/(2!)³ schedules.
			// Discarding the independent write leaves six distinct histories.
			if all != 90 || len(want) != 6 || reduced >= all {
				t.Errorf("exhaustive = %d, DPOR = %d, histories = %d", all, reduced, len(want))
			}
			failures := 0
			for o := range want {
				if !o.linearizable {
					failures++
				}
			}
			// Only a read that starts after the stale write returns is illegal.
			if tt.racy && failures != 1 || !tt.racy && failures != 0 {
				t.Errorf("got %d non-linearizable histories", failures)
			}
			t.Logf("exhaustive=%d DPOR=%d histories=%d failures=%d", all, reduced, len(want), failures)
		})
	}
}
