package fuzztape

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
)

func opMutTestMachine() Machine[*[]string] {
	return Machine[*[]string]{
		MaxOps: 10,
		Init:   func(*T) *[]string { s := []string{}; return &s },
		Ops: []Op[*[]string]{
			NewOp("a", IntRange(0, 1000), func(_ *T, s *[]string, v int) {
				*s = append(*s, fmt.Sprintf("a(%d)", v))
			}),
			NewOp("b", IntRange(0, 1000), func(_ *T, s *[]string, v int) {
				*s = append(*s, fmt.Sprintf("b(%d)", v))
			}),
			NewOp("c", IntRange(0, 1000), func(_ *T, s *[]string, v int) {
				*s = append(*s, fmt.Sprintf("c(%d)", v))
			}),
		},
	}
}

func decodeTrace(m Machine[*[]string], data []byte) []string {
	var got []string
	m.Init = func(*T) *[]string { got = nil; return &got }
	m.Exec(data)
	return got
}

func encodeOp(opIdx uint64, arg uint64) []byte {
	sel, ok := encodeIntN(nil, 3, opIdx)
	if !ok {
		panic("bad opIdx")
	}
	v, ok := encodeIntN(nil, 1001, arg)
	if !ok {
		panic("bad arg")
	}
	return append(sel, v...)
}

func TestOpRegions(t *testing.T) {
	m := opMutTestMachine()
	op0 := encodeOp(0, 111)
	op1 := encodeOp(1, 222)
	op2 := encodeOp(2, 333)
	data := slices.Concat(op0, op1, op2)

	log := new(choiceLog)
	m.exec1(data, nil, log)
	ops := opRegions(log, len(data))
	if len(ops) != 3 {
		t.Fatalf("len(opRegions) = %d, want 3", len(ops))
	}
	want := []region{
		{0, len(op0)},
		{len(op0), len(op0) + len(op1)},
		{len(op0) + len(op1), len(data)},
	}
	if !slices.Equal(ops, want) {
		t.Fatalf("opRegions = %v, want %v", ops, want)
	}
}

func TestMutateOpsOperators(t *testing.T) {
	m := opMutTestMachine()
	op0 := encodeOp(0, 111)
	op1 := encodeOp(1, 222)
	op2 := encodeOp(2, 333)
	donor := encodeOp(0, 777)
	data := slices.Concat(op0, op1, op2)

	log := new(choiceLog)
	m.exec1(data, nil, log)
	base := []string{"a(111)", "b(222)", "c(333)"}
	if got := decodeTrace(m, data); !slices.Equal(got, base) {
		t.Fatalf("base trace = %v, want %v", got, base)
	}

	t.Run("delete", func(t *testing.T) {
		rng := rand.New(rand.NewSource(1))
		out, ok := mutateOps(rng, data, log, nil, opMutDelete)
		if !ok {
			t.Fatal("delete returned ok=false")
		}
		got := decodeTrace(m, out)
		if len(got) != 2 {
			t.Fatalf("delete trace = %v, want length 2", got)
		}
		for _, tok := range got {
			if !slices.Contains(base, tok) {
				t.Fatalf("delete corrupted op argument: %v", got)
			}
		}
	})

	t.Run("duplicate", func(t *testing.T) {
		rng := rand.New(rand.NewSource(1))
		out, ok := mutateOps(rng, data, log, nil, opMutDuplicate)
		if !ok {
			t.Fatal("duplicate returned ok=false")
		}
		got := decodeTrace(m, out)
		if len(got) != 4 {
			t.Fatalf("duplicate trace = %v, want length 4", got)
		}
		adj := false
		for i := 0; i+1 < len(got); i++ {
			if got[i] == got[i+1] {
				adj = true
			}
		}
		if !adj {
			t.Fatalf("duplicate trace %v has no adjacent repeated op with intact arg", got)
		}
	})

	t.Run("swap", func(t *testing.T) {
		rng := rand.New(rand.NewSource(1))
		out, ok := mutateOps(rng, data, log, nil, opMutSwap)
		if !ok {
			t.Fatal("swap returned ok=false")
		}
		got := decodeTrace(m, out)
		if len(got) != 3 || slices.Equal(got, base) {
			t.Fatalf("swap trace = %v, want permutation of %v", got, base)
		}
		sortedGot := slices.Clone(got)
		slices.Sort(sortedGot)
		if !slices.Equal(sortedGot, base) {
			t.Fatalf("swap corrupted op args: got %v, want multiset %v", got, base)
		}
	})

	t.Run("move", func(t *testing.T) {
		rng := rand.New(rand.NewSource(1))
		out, ok := mutateOps(rng, data, log, nil, opMutMove)
		if !ok {
			t.Fatal("move returned ok=false")
		}
		got := decodeTrace(m, out)
		if len(got) != 3 || slices.Equal(got, base) {
			t.Fatalf("move trace = %v, want permutation of %v", got, base)
		}
		sortedGot := slices.Clone(got)
		slices.Sort(sortedGot)
		if !slices.Equal(sortedGot, base) {
			t.Fatalf("move corrupted op args: got %v, want multiset %v", got, base)
		}
	})

	t.Run("splice", func(t *testing.T) {
		rng := rand.New(rand.NewSource(1))
		pool := [][]byte{donor}
		out, ok := mutateOps(rng, data, log, pool, opMutSplice)
		if !ok {
			t.Fatal("splice returned ok=false")
		}
		got := decodeTrace(m, out)
		if !slices.Contains(got, "a(777)") {
			t.Fatalf("splice trace = %v, want donor a(777) intact", got)
		}
	})
}

func TestOpMutGuards(t *testing.T) {
	// Stateless (MaxOps == 1) must not populate opPool or emit op mutants.
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{
			NewOp("one", IntRange(0, 100), func(ft *T, _ struct{}, v int) {
				ft.Target(float64(v), "v")
			}),
		},
	}
	s := newSearch(1, 40)
	s.maxOps = m.MaxOps
	hunt(s, 40, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
		log := new(choiceLog)
		r := m.exec1(data, nil, log)
		if !r.hasApplied() {
			log = nil
		}
		return r.targets, log, true, true
	})
	if len(s.opPool) != 0 {
		t.Fatalf("MaxOps=1 populated opPool with %d entries; want 0", len(s.opPool))
	}
}

// TestOpMutMultiArgTargetedStreak checks that op-level mutation reliably
// solves a stateful targeted machine whose ops take multi-byte arguments
// and must repeat a qualifying op without corrupting its argument encoding.
func TestOpMutMultiArgTargetedStreak(t *testing.T) {
	type st struct {
		streak int
	}
	m := Machine[*st]{
		MaxOps: 30,
		Init:   func(*T) *st { return new(st) },
		Ops: []Op[*st]{
			NewOp("add", IntRange(0, 100), func(_ *T, s *st, v int) {
				if v >= 40 && v <= 60 {
					s.streak++
				} else {
					s.streak = 0
				}
			}),
			NewOp("reset", IntRange(0, 100), func(_ *T, s *st, _ int) {
				s.streak = 0
			}),
			NewOp("noop", IntRange(0, 100), func(_ *T, _ *st, _ int) {}),
		},
		Check: func(ft *T, s *st) {
			ft.Target(float64(s.streak), "streak")
			if s.streak >= 8 {
				ft.Fatalf("streak=%d", s.streak)
			}
		},
	}
	const budget, seeds = 1000, 10
	found := 0
	for seed := int64(1); seed <= seeds; seed++ {
		if casesToFailure(m, seed, budget) > 0 {
			found++
		}
	}
	t.Logf("opmut multi-arg streak: found %d/%d in %d cases", found, seeds, budget)
	if found < 8 {
		t.Fatalf("opmut multi-arg streak: found %d/%d seeds in %d cases; want >= 8", found, seeds, budget)
	}
}

func TestTargetOpTracking(t *testing.T) {
	// Target peaks at op 2 (value 5), then drops at op 3 and stays lower at op 4.
	scores := []float64{1, 3, 5, 2, 5} // tie at op 4 should NOT overwrite op 2
	m := Machine[*int]{
		MaxOps: 5,
		Init: func(ft *T) *int {
			ft.Target(10, "initOnly")
			return new(int)
		},
		Ops: []Op[*int]{
			{Name: "step", Apply: func(ft *T, idx *int) {
				if *idx < len(scores) {
					ft.Target(scores[*idx], "peak")
				}
				*idx++
			}},
		},
	}
	data := []byte{0, 0, 0, 0, 0}
	log := new(choiceLog)
	res := m.exec1(data, nil, log)
	if got := res.targetOps["peak"]; got != 2 {
		t.Errorf("res.targetOps[peak] = %d, want 2", got)
	}
	if got := res.targetOps["initOnly"]; got != -1 {
		t.Errorf("res.targetOps[initOnly] = %d, want -1", got)
	}
	if got := log.targetOps["peak"]; got != 2 {
		t.Errorf("log.targetOps[peak] = %d, want 2", got)
	}
}

func TestMutateOpsNearFocusesEdits(t *testing.T) {
	m := opMutTestMachine()
	m.MaxOps = 25
	var data []byte
	for i := range 20 {
		data = append(data, encodeOp(uint64(i%3), uint64(100+i))...)
	}
	log := new(choiceLog)
	m.exec1(data, nil, log)

	rng := rand.New(rand.NewSource(1))
	near := 0
	const trials = 200
	const focus = 10
	for range trials {
		out, ok := mutateOpsNear(rng, data, log, nil, opMutDuplicate, focus)
		if !ok {
			t.Fatal("mutateOpsNear(duplicate) returned ok=false")
		}
		got := decodeTrace(m, out)
		if len(got) != 21 {
			t.Fatalf("len(got) = %d, want 21", len(got))
		}
		// Find which index was duplicated.
		for i := max(0, focus-2); i <= focus && i+1 < len(got); i++ {
			if got[i] == got[i+1] {
				near++
				break
			}
		}
	}
	// Uniform would be ~3/20 = 15% (~30/200); focused should be >= 120/200 (60%).
	if near < 120 {
		t.Fatalf("focused duplicate hit near focus %d/%d times; want >= 120", near, trials)
	}
}

// TestTargetedOpMutSolvesLongStreak checks that biasing op-level edits near
// the step where T.Target last improved solves retry>15 in a tight 300-case
// budget across seeds, where unfocused op-level mutation falls short.
func TestTargetedOpMutSolvesLongStreak(t *testing.T) {
	m := retryBug(15).machine(armOn)
	m.MaxOps = 60
	const budget, seeds = 300, 12
	found := 0
	for seed := int64(1); seed <= seeds; seed++ {
		if casesToFailure(m, seed, budget) > 0 {
			found++
		}
	}
	t.Logf("targeted opmut retry>15 (budget=%d): found %d/%d", budget, found, seeds)
	if found < 10 {
		t.Fatalf("targeted opmut retry>15 (budget=%d): found %d/%d; want >= 10", budget, found, seeds)
	}
}
func TestAblationOpMutDefaultMask(t *testing.T) {
	if got := defaultOpMutMask(); got != opMutAll {
		t.Fatalf("defaultOpMutMask() = %v, want %v", got, opMutAll)
	}
	prev := opMutDefaultMask
	t.Cleanup(func() { opMutDefaultMask = prev })

	opMutDefaultMask = 0
	s := newSearch(1, 10)
	if s.opMutMask != 0 {
		t.Fatalf("newSearch().opMutMask = %v, want 0", s.opMutMask)
	}

	opMutDefaultMask = opMutDelete | opMutSwap
	s = newSearch(1, 10)
	if s.opMutMask != opMutDelete|opMutSwap {
		t.Fatalf("newSearch().opMutMask = %v, want %v", s.opMutMask, opMutDelete|opMutSwap)
	}
}
