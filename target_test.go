package fuzztape

import (
	"bytes"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"slices"
	"sync"
	"testing"
)

var targetBench = flag.Bool("fuzztape.targetbench", false, "run the Target cases-to-failure benchmark")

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
		s.observe(d, nil, map[string]float64{"x": 1})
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
	return casesToFailureIn(m, newSearch(seed, budget), budget)
}

// casesToFailureIn is casesToFailure with the search s.
func casesToFailureIn[S any](m Machine[S], s *search, budget int) int {
	if m.MaxOps > 0 {
		s.maxOps = m.MaxOps
	}
	failed := 0
	hunt(s, budget, func(i int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
		log := &choiceLog{swarm: swarmFor(s, m.Ops), reuse: reuseFor(s)}
		r := m.exec1(data, nil, log)
		if r.Failure != nil {
			failed = i + 1
			return nil, log, false, false
		}
		if !r.hasApplied() {
			log = nil
		}
		return r.targets, log, true, true
	})
	return failed
}

// TestTargetReachesDeepState checks that steering finds bugs the same
// search without a metric mostly does not, over fixed seeds. The flat
// arm uses the same mutator with a constant score, so the difference is
// the guidance, not the mutation. One seed can be unlucky either way, so
// the test compares how many of eight seeds each arm finds the bug at.
func TestTargetReachesDeepState(t *testing.T) {
	const budget, seeds = 3000, 8
	// Disable swarm testing here so this test isolates T.Target guidance
	// against armFlat; with swarm enabled, armFlat alone solves both bugs.
	// Use queue>45 so full-length random tapes do not reach the threshold by
	// unguided random walk alone.
	runNoSwarm := func(m Machine[*int], seed int64) int {
		s := newSearch(seed, budget)
		s.noSwarm = true
		return casesToFailureIn(m, s, budget)
	}
	for _, bug := range []plantedBug{retryBug(15), queueBug(45)} {
		on, flat := 0, 0
		for seed := int64(1); seed <= seeds; seed++ {
			if runNoSwarm(bug.machine(armOn), seed) > 0 {
				on++
			}
			if runNoSwarm(bug.machine(armFlat), seed) > 0 {
				flat++
			}
		}
		if on < seeds/4 || on < flat+seeds/4 {
			t.Errorf("%s: found at %d of %d seeds with the metric, %d with a flat score, in %d cases; want at least %d, and %d more than flat", bug.name, on, seeds, flat, budget, seeds/4, seeds/4)
		}
		t.Logf("%s: on %d/%d, flat %d/%d", bug.name, on, seeds, flat, seeds)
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

func TestStepped(t *testing.T) {
	wide := choice{kind: intNChoice, n: 9, bound: 1000, value: 500}
	for _, tt := range []struct {
		name string
		c    choice
		down bool
		step uint64
		want uint64
		ok   bool
	}{
		{"up", wide, false, 4, 504, true},
		{"down", wide, true, 4, 496, true},
		{"clamped up", wide, false, 1 << 20, 999, true},
		{"clamped down", wide, true, 1 << 20, 0, true},
		{"at top", choice{kind: intNChoice, n: 9, bound: 1000, value: 999}, false, 1, 0, false},
		{"at bottom", choice{kind: intNChoice, n: 1, bound: 1000}, true, 1, 0, false},
		{"uint64 top", choice{kind: uint64Choice, n: 8, value: math.MaxUint64 - 1}, false, 8, math.MaxUint64, true},
		{"narrow", choice{kind: intNChoice, n: 9, bound: 256, value: 5}, false, 1, 6, true},
		{"bound 1", choice{kind: intNChoice, n: 1, bound: 1, value: 0}, false, 1, 0, false},
		{"byte", choice{kind: byteChoice, n: 1, value: 5}, false, 1, 0, false},
		{"bool", choice{kind: boolChoice, n: 1}, false, 1, 0, false},
		{"past end", choice{kind: intNChoice, n: 0, bound: 1000, over: true}, false, 1, 0, false},
	} {
		got, ok := stepped(tt.c, tt.down, tt.step)
		if got != tt.want || ok != tt.ok {
			t.Errorf("%s: stepped = %d, %v; want %d, %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}

// TestClimbReachesValue checks, at fixed seeds, that steering finds the one
// value in 2^30 a test scores closeness to, which byte mutation of the
// best input does not reach in 5000 cases at any of 40 seeds.
func TestClimbReachesValue(t *testing.T) {
	const budget = 1000
	m := secretValue(armOn)
	for _, seed := range []int64{1, 2, 3} {
		if n := casesToFailure(m, seed, budget); n == 0 {
			t.Errorf("seed %d: secret not found in %d cases", seed, budget)
		}
	}
}

// TestClimbPassesFailures checks that a climb step whose input fails is
// counted as a miss when Run keeps searching after a failure, rather
// than proposed again for the rest of the run.
func TestClimbPassesFailures(t *testing.T) {
	m := secretValue(armOn)
	s := newSearch(1, 2000)
	var last []byte
	repeats, steps := 0, 0
	hunt(s, 2000, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
		log := new(choiceLog)
		r := m.exec1(data, nil, log)
		if s.climbing != nil {
			// Every climb step fails.
			steps++
			if bytes.Equal(data, last) {
				repeats++
			}
			last = data
			return nil, log, false, true
		}
		return r.targets, log, r.Failure == nil, true
	})
	if steps == 0 || repeats > steps/2 {
		t.Fatalf("%d of %d failing climb steps repeated the step before; want few", repeats, steps)
	}
}

// TestSearchMultiStepLength checks that a Machine with MaxOps=50 actually
// reaches ~50 steps per case (both for 0-arg ops and multi-arg ops), instead
// of running out of tape around 16-25 steps.
func TestSearchMultiStepLength(t *testing.T) {
	type arg struct{ k, v int }
	kvGen := Gen[arg](func(tp *Tape) arg {
		return arg{k: IntRange(0, 15)(tp), v: IntRange(0, 100)(tp)}
	})
	noHealth := Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1}
	for _, tc := range []struct {
		name string
		ops  []Op[*int]
	}{
		{
			name: "zero-arg",
			ops: []Op[*int]{
				{Name: "a", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "b", Apply: func(_ *T, n *int) { *n++ }},
			},
		},
		{
			name: "two-arg",
			ops: []Op[*int]{
				NewOp("save", kvGen, func(_ *T, n *int, _ arg) { *n++ }),
				NewOp("del", IntRange(0, 15), func(_ *T, n *int, _ int) { *n++ }),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lens []int
			m := Machine[*int]{
				Name:   "test_multistep_" + tc.name,
				MaxOps: 50,
				Health: noHealth,
				Init: func(ft *T) *int {
					n := new(int)
					ft.Cleanup(func() { lens = append(lens, *n) })
					return n
				},
				Ops: tc.ops,
			}
			origWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chdir(origWD) }()
			m.Run(t, 50)
			slices.Sort(lens)
			med := lens[len(lens)/2]
			mx := lens[len(lens)-1]
			t.Logf("%s: median=%d max=%d (want median>=45, max==50)", tc.name, med, mx)
			if med < 45 || mx < 50 {
				t.Errorf("%s: steps median=%d max=%d; want median>=45 and max==50", tc.name, med, mx)
			}
		})
	}
}

// TestTargetedStatefulChoiceMutate checks that targeted search reliably solves
// a 4-op zero-arg stateful machine (MaxOps=50) using choice-aligned mutation
// and trimmed best-input tapes instead of corrupting 9-byte IntN framing.
func TestTargetedStatefulChoiceMutate(t *testing.T) {
	m := retryBug(15).machine(armOn)
	m.MaxOps = 50
	const budget, seeds = 3000, 8
	found := 0
	for seed := int64(1); seed <= seeds; seed++ {
		if casesToFailure(m, seed, budget) > 0 {
			found++
		}
	}
	t.Logf("retry>15 (MaxOps=50): found %d/%d in %d cases", found, seeds, budget)
	if found < 7 {
		t.Fatalf("retry>15 (MaxOps=50): found %d/%d seeds in %d cases; want >= 7", found, seeds, budget)
	}
}

// TestClimbSmallIntAndSkipsOpSelector verifies that:
//  1. climb steps small-bound non-selector intNChoice draws (IntRange(0, 100)),
//     reaching a targeted sum across 8 bounded integers reliably, and
//  2. climb NEVER steps op-selector choices (identified via top-level op spans).
func TestClimbSmallIntAndSkipsOpSelector(t *testing.T) {
	t.Run("climbs_small_non_selector", func(t *testing.T) {
		m := Machine[*struct{}]{
			MaxOps: 1,
			Init:   func(*T) *struct{} { return &struct{}{} },
			Ops: []Op[*struct{}]{
				{Name: "eval", Apply: func(ft *T, _ *struct{}) {
					sum := 0
					for range 8 {
						sum += IntRange(0, 100)(ft.Tape)
					}
					ft.Target(float64(sum), "sum")
					if sum >= 780 {
						ft.Fatalf("hit sum %d", sum)
					}
				}},
			},
		}
		found := 0
		for seed := int64(1); seed <= 10; seed++ {
			if n := casesToFailure(m, seed, 200); n > 0 {
				found++
			}
		}
		t.Logf("small-int climb (8x IntRange(0,100) >= 780): found %d/10 seeds in 200 cases", found)
		if found < 9 {
			t.Fatalf("found %d/10 seeds; want >= 9", found)
		}
	})

	t.Run("never_climbs_op_selector", func(t *testing.T) {
		m := Machine[*int]{
			MaxOps: 10,
			Init:   func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "a", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "b", Apply: func(_ *T, n *int) { *n += 2 }},
				{Name: "c", Apply: func(_ *T, n *int) { *n += 3 }},
				{Name: "d", Apply: func(_ *T, n *int) { *n += 4 }},
			},
		}
		// All ops have 0 args, so EVERY choice in log.choices is an op selector.
		data := []byte{0, 1, 2, 3, 0, 1, 2, 3}
		log := new(choiceLog)
		m.exec1(data, nil, log)
		if len(log.choices) == 0 {
			t.Fatal("expected op-selector choices in log")
		}
		sel := opSelectors(log)
		if len(sel) != len(log.choices) {
			t.Fatalf("opSelectors = %d, choices = %d; want all choices to be selectors", len(sel), len(log.choices))
		}
		s := newSearch(1, 100)
		s.best["score"] = scored{data: data, log: log, score: 1}
		if _, ok := s.step("score"); ok {
			t.Fatal("climb stepped an op-selector choice; want op selectors skipped")
		}
	})
}

// TestSearchFullLengthStatefulTapes verifies that stateful random tapes reach
// MaxOps on ~90% of random cases (>= 80%) rather than running out early.
func TestSearchFullLengthStatefulTapes(t *testing.T) {
	m := Machine[*int]{
		MaxOps: 50,
		Init:   func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewOp("set", IntRange(0, 100), func(_ *T, n *int, _ int) { *n++ }),
			NewOp("add", IntRange(0, 100), func(_ *T, n *int, _ int) { *n++ }),
			{Name: "pair", Apply: func(ft *T, n *int) {
				_ = IntRange(0, 100)(ft.Tape)
				_ = IntRange(0, 100)(ft.Tape)
				*n++
			}},
			{Name: "nop", Apply: func(_ *T, n *int) { *n++ }},
		},
	}
	const cases = 80
	s := newSearch(11, cases)
	s.maxOps = m.MaxOps
	total, hitMax := 0, 0
	hunt(s, cases, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
		log := &choiceLog{swarm: swarmFor(s, m.Ops)}
		r := m.exec1(data, nil, log)
		if r.Failure != nil {
			t.Fatalf("unexpected failure: %v", r.Failure)
		}
		if s.random {
			total++
			if len(r.Records) == m.MaxOps {
				hitMax++
			}
		}
		return r.targets, log, true, true
	})
	t.Logf("stateful random cases: hitMax=%d/%d (%.1f%%)", hitMax, total, 100*float64(hitMax)/float64(max(total, 1)))
	if total < 20 {
		t.Fatalf("too few random cases: %d", total)
	}
	if hitMax*100 < total*80 {
		t.Errorf("hitMax = %d/%d (%.1f%%); want >= 80%%", hitMax, total, 100*float64(hitMax)/float64(total))
	}
}

// TestStatelessTargetEscapesLocalOptimum verifies that stateless targeted
// search still runs multi-byte mutations alongside single-choice climbing so
// it escapes local optima where single-choice edits cannot improve the score,
// and that swarmFor keeps the initial random cases all-ops for tiny budgets.
func TestStatelessTargetEscapesLocalOptimum(t *testing.T) {
	t.Run("escapes_binpack_local_optimum", func(t *testing.T) {
		firstFit := func(xs [8]int) (bins, sum int) {
			var load [8]int
			for _, x := range xs {
				if x == 0 {
					continue
				}
				sum += x
				placed := false
				for i := range bins {
					if load[i]+x <= 100 {
						load[i] += x
						placed = true
						break
					}
				}
				if !placed {
					load[bins] = x
					bins++
				}
			}
			return bins, sum
		}
		m := Machine[*struct{}]{
			MaxOps: 1,
			Init:   func(*T) *struct{} { return &struct{}{} },
			Ops: []Op[*struct{}]{
				{Name: "pack", Apply: func(ft *T, _ *struct{}) {
					var xs [8]int
					for i := range xs {
						xs[i] = IntRange(0, 100)(ft.Tape)
					}
					bins, sum := firstFit(xs)
					ft.Target(float64(bins)*100-float64(max(0, sum-265)), "ratio")
					if sum <= 265 && bins >= 5 {
						ft.Fatalf("bins=%d sum=%d", bins, sum)
					}
				}},
			},
		}
		found := 0
		for seed := int64(1); seed <= 10; seed++ {
			if n := casesToFailure(m, seed, 3000); n > 0 {
				found++
			}
		}
		t.Logf("binpack local-optimum escape: found %d/10 seeds in 3000 cases", found)
		if found < 5 {
			t.Fatalf("found %d/10 seeds; want >= 5 (stateless mutate starved?)", found)
		}
	})

	t.Run("initial_cases_all_ops", func(t *testing.T) {
		ops := []Op[*int]{
			{Name: "a", Apply: func(*T, *int) {}},
			{Name: "b", Apply: func(*T, *int) {}},
			{Name: "c", Apply: func(*T, *int) {}},
			{Name: "d", Apply: func(*T, *int) {}},
		}
		s := newSearch(1, 20)
		s.maxOps = 50
		for i := range 4 {
			_ = s.next()
			sw := swarmFor(s, ops)
			wantNil := i%2 == 0 // randCount 1, 3 are all-ops; 2, 4 are swarm
			if (sw == nil) != wantNil {
				t.Fatalf("case %d: swarmFor nil=%v, want %v", i, sw == nil, wantNil)
			}
		}
	})
}

// TestTargetFromGoroutine checks that T.Target called from a goroutine
// while an op, a Check or the cleanups run does not race with the
// execution publishing the op index of each label. Run it with -race.
func TestTargetFromGoroutine(t *testing.T) {
	score := func(v *T, _ int) {
		done := make(chan struct{})
		v.Cleanup(func() { <-done })
		go func() {
			defer close(done)
			v.Target(1, "score")
		}()
	}
	for _, stage := range []string{"Apply", "Check"} {
		t.Run(stage, func(t *testing.T) {
			m := Machine[int]{
				Init:   func(*T) int { return 0 },
				Ops:    []Op[int]{{Name: "one", Apply: func(*T, int) {}}},
				MaxOps: 1,
				Health: Health{MaxOverrun: 1},
			}
			if stage == "Apply" {
				m.Ops[0].Apply = score
			} else {
				m.Check = score
			}
			m.Run(t, 50)
		})
	}
}
