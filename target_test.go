package fuzztape

import (
	"bytes"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sync"
	"testing"
)

var targetBench = flag.Bool("fuzztape.targetbench", false, "run the Target cases-to-failure benchmark")

// TestSearchKeepsSeedStream checks that a search no input has scored
// generates exactly the inputs Run generated before Target existed, so a
// seed printed by an older Run still names the same cases.
func TestSearchKeepsSeedStream(t *testing.T) {
	for _, seed := range []int64{1, 2, 42, -7} {
		rng := rand.New(rand.NewSource(seed))
		s := newSearch(seed, 100)
		for i := range 100 {
			want := make([]byte, 16+rng.Intn(496))
			rng.Read(want)
			if got := s.next(); !bytes.Equal(got, want) {
				t.Fatalf("seed %d case %d: search diverged from the unsteered stream", seed, i)
			}
			s.observe(want, nil)
		}
	}
}

// TestSearchRandomStreamUnshifted checks that steering never shifts the
// random inputs: with a label scored, the random inputs a search still
// draws are the unsteered stream, in order.
func TestSearchRandomStreamUnshifted(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	var want [][]byte
	for range 200 {
		d := make([]byte, 16+rng.Intn(496))
		rng.Read(d)
		want = append(want, d)
	}
	s := newSearch(3, 200)
	k := 0
	for range 200 {
		d := s.next()
		if k < len(want) && bytes.Equal(d, want[k]) {
			k++
		}
		s.observe(d, map[string]float64{"x": 1})
	}
	if k < 50 || k == 200 {
		t.Fatalf("matched %d of 200 random inputs in order; want the first quarter plus about a quarter of the rest", k)
	}
}

func TestTargetRecordsMaxPerLabel(t *testing.T) {
	m := Machine[int]{
		Init: func(t *T) int {
			t.Target(3, "a")
			t.Target(math.NaN(), "a")
			t.Target(1, "a")
			var wg sync.WaitGroup
			wg.Go(func() { t.Target(-2, "b") })
			wg.Wait()
			t.Target(5, "")
			return 0
		},
		Ops: []Op[int]{{Name: "nop", Apply: func(*T, int) {}}},
	}
	got := m.Exec([]byte{0}).targets
	want := map[string]float64{"a": 3, "b": -2, "": 5}
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("targets[%q] = %v, want %v", k, got[k], v)
		}
	}
}

// NewT has no machine around it, so Target is a no-op rather than a crash.
func TestTargetOnNewT(t *testing.T) {
	NewT(t, nil).Target(1, "x")
}

// targetArm selects what a planted bug reports to Target.
type targetArm int

const (
	armOff  targetArm = iota // no Target calls: plain Run
	armOn                    // the metric the bug depends on
	armFlat                  // a constant: same mutator, no guidance
)

func (a targetArm) String() string { return [...]string{"off", "on", "flat"}[a] }

func (a targetArm) report(t *T, v float64, label string) {
	switch a {
	case armOn:
		t.Target(v, label)
	case armFlat:
		t.Target(0, label)
	}
}

// A plantedBug is a machine whose failure needs a metric to reach a value
// random inputs do not reach.
type plantedBug struct {
	name    string
	machine func(targetArm) Machine[*int]
}

// queueBug fails once a queue holds more than depth items. Push and pop
// are equally likely, so random inputs, at most 511 bytes and so at most
// 511 ops, random-walk to a depth of a few dozen at most.
func queueBug(depth int) plantedBug {
	return plantedBug{
		name: fmt.Sprintf("queue>%d", depth),
		machine: func(arm targetArm) Machine[*int] {
			return Machine[*int]{
				Init: func(*T) *int { return new(int) },
				Ops: []Op[*int]{
					{Name: "push", Apply: func(t *T, q *int) { *q++ }},
					{Name: "pop", When: func(q *int) bool { return *q > 0 }, Apply: func(t *T, q *int) { *q-- }},
				},
				Check: func(t *T, q *int) {
					arm.report(t, float64(*q), "depth")
					if *q > depth {
						t.Fatalf("queue depth %d", *q)
					}
				},
				MaxOps: 4096,
			}
		},
	}
}

// retryBug fails once more than limit consecutive attempts fail. Each op
// is one of four, so a run of limit+1 failures is (1/4)^(limit+1) likely
// at any position.
func retryBug(limit int) plantedBug {
	return plantedBug{
		name: fmt.Sprintf("retry>%d", limit),
		machine: func(arm targetArm) Machine[*int] {
			return Machine[*int]{
				Init: func(*T) *int { return new(int) },
				Ops: []Op[*int]{
					{Name: "fail", Apply: func(t *T, n *int) { *n++ }},
					{Name: "ok", Apply: func(t *T, n *int) { *n = 0 }},
					{Name: "read", Apply: func(t *T, n *int) {}},
					{Name: "write", Apply: func(t *T, n *int) { *n = 0 }},
				},
				Check: func(t *T, n *int) {
					arm.report(t, float64(*n), "retries")
					if *n > limit {
						t.Fatalf("%d consecutive retries", *n)
					}
				},
				MaxOps: 4096,
			}
		},
	}
}

// casesToFailure runs the search Run runs, with exec1 as the oracle, and
// returns the 1-based case that first failed, or 0 if none did.
func casesToFailure[S any](m Machine[S], seed int64, budget int) int {
	failed := 0
	hunt(newSearch(seed, budget), budget, func(i int, data []byte) (map[string]float64, bool, bool) {
		r := m.exec1(data, nil, nil)
		if r.Failure != nil {
			failed = i + 1
			return nil, false, false
		}
		return r.targets, true, true
	})
	return failed
}

// TestTargetReachesDeepState checks that steering finds a bug the same
// search without a metric does not, at fixed seeds. The flat arm uses
// the same mutator with a constant score, so the difference is the
// guidance, not the mutation.
func TestTargetReachesDeepState(t *testing.T) {
	const budget = 3000
	for _, bug := range []plantedBug{retryBug(15), queueBug(30)} {
		for _, seed := range []int64{1, 4} {
			on := casesToFailure(bug.machine(armOn), seed, budget)
			flat := casesToFailure(bug.machine(armFlat), seed, budget)
			if on == 0 || flat != 0 {
				t.Errorf("%s seed %d: cases to failure on=%d flat=%d (0 = not found in %d); want on found, flat not", bug.name, seed, on, flat, budget)
			}
		}
	}
}

// TestTargetBench measures cases to failure for each planted bug under
// each arm. Run it with -fuzztape.targetbench.
func TestTargetBench(t *testing.T) {
	if !*targetBench {
		t.Skip("run with -fuzztape.targetbench")
	}
	const budget, seeds = 5000, 20
	bugs := []plantedBug{retryBug(5), retryBug(15), queueBug(30), queueBug(200)}
	t.Logf("budget %d cases, seeds 1..%d", budget, seeds)
	t.Logf("| bug | arm | found | median cases (found seeds) | cases per seed (0 = not found) |")
	t.Logf("|---|---|---|---|---|")
	for _, bug := range bugs {
		for _, arm := range []targetArm{armOff, armFlat, armOn} {
			m := bug.machine(arm)
			var all, found []int
			for seed := int64(1); seed <= seeds; seed++ {
				n := casesToFailure(m, seed, budget)
				all = append(all, n)
				if n > 0 {
					found = append(found, n)
				}
			}
			med := "-"
			if len(found) > 0 {
				slices.Sort(found)
				med = fmt.Sprint(found[len(found)/2])
			}
			t.Logf("| %s | %s | %d/%d | %s | %v |", bug.name, arm, len(found), seeds, med, all)
		}
	}
}
