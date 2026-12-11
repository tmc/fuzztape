package fuzztape

import (
	"bytes"
	"math/rand"
	"os"
	"slices"
	"testing"
)

// TestSearchKeepsSeedStream checks that splicing produces span mutants
// between random inputs without breaking determinism of the random stream.
func TestSearchKeepsSeedStream(t *testing.T) {
	m := dupRecord()
	for _, seed := range []int64{1, 2, 42, -7} {
		// Only a steered search splices (see search.splicing); this
		// one splices as a steered one does, without the steering.
		s := newSearch(seed, 200)
		s.spliceAlways = true
		mutants := 0
		for range 200 {
			got := s.next()
			if !s.random {
				mutants++
			}
			log := new(choiceLog)
			m.exec1(got, nil, log)
			s.observe(got, log, nil)
		}
		if mutants < 50 || mutants > 100 {
			t.Errorf("seed %d: %d of 200 inputs were span mutants; want one after most random inputs", seed, mutants)
		}
	}
}

// TestSearchDeterministic checks that a seed names the same inputs, span
// mutants and steered mutants included, on every run.
func TestSearchDeterministic(t *testing.T) {
	m := secretValue(armOn)
	inputs := func() [][]byte {
		var out [][]byte
		s := newSearch(9, 600)
		for range 600 {
			d := s.next()
			out = append(out, d)
			log := new(choiceLog)
			r := m.exec1(d, nil, log)
			s.observe(d, log, r.targets)
		}
		return out
	}
	a, b := inputs(), inputs()
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			t.Fatalf("case %d differs between two searches with one seed", i)
		}
	}
}

func TestRegions(t *testing.T) {
	log := new(choiceLog)
	dupRecord().exec1(bytes.Repeat([]byte{0}, 4), nil, log)
	// Four zero bytes are two puts of an empty record, each an
	// IntN(3) selecting the op and an IntN(5) length: groups of the
	// puts' arguments, their SliceOf spans, and the lengths, but not
	// the selectors.
	want := [][]region{
		{{1, 2}, {3, 4}},
		{{1, 2}, {3, 4}},
		{{1, 2}, {3, 4}},
	}
	if got := regions(log); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("regions = %v, want %v", got, want)
	}
}

// TestValueReuseAcrossOps checks that unscored searches reuse previously
// drawn composite values both within the same op (dupRecord) and across
// distinct ops sharing a composite argument type (login/use string token).
func TestValueReuseAcrossOps(t *testing.T) {
	const budget = 1000
	t.Run("dupRecord", func(t *testing.T) {
		for _, seed := range []int64{1, 2, 3} {
			if n := casesToFailure(dupRecord(), seed, budget); n == 0 {
				t.Errorf("dupRecord seed %d: not found in %d cases without T.Target", seed, budget)
			}
		}
	})
	t.Run("stringTokenAcrossOps", func(t *testing.T) {
		const alpha = "abcdefgh01234567"
		tokGen := Gen[string](func(tp *Tape) string {
			g := IntRange(0, len(alpha)-1)
			b := [4]byte{alpha[g(tp)], alpha[g(tp)], alpha[g(tp)], alpha[g(tp)]}
			return string(b[:])
		})
		m := Machine[*map[string]bool]{
			MaxOps: 50,
			Init:   func(*T) *map[string]bool { s := map[string]bool{}; return &s },
			Ops: []Op[*map[string]bool]{
				NewOp("login", tokGen, func(_ *T, s *map[string]bool, tok string) { (*s)[tok] = true }),
				NewOp("use", tokGen, func(ft *T, s *map[string]bool, tok string) {
					if (*s)[tok] {
						ft.Fatalf("replayed token %q", tok)
					}
				}),
				{Name: "expire", Apply: func(_ *T, s *map[string]bool) { clear(*s) }},
			},
		}
		for _, seed := range []int64{1, 2, 3} {
			if n := casesToFailure(m, seed, budget); n == 0 {
				t.Errorf("stringTokenAcrossOps seed %d: not found in %d cases without T.Target", seed, budget)
			}
		}
	})
}

// TestSpliceReachesAgreeingValues checks, at fixed seeds, that the search
// finds bugs needing two ops to agree on a value no random input repeats.
func TestSpliceReachesAgreeingValues(t *testing.T) {
	const budget = 1000
	for _, bug := range []searchBug{splicedBug("staleToken", staleToken()), splicedBug("dupRecord", dupRecord())} {
		for _, seed := range []int64{1, 2, 3} {
			if n := bug.cases(seed, budget); n == 0 {
				t.Errorf("%s seed %d: not found in %d cases", bug.name, seed, budget)
			}
		}
	}
}

// scoredFlat returns m reporting a constant T.Target score, which turns
// on Run's span mutation without steering it anywhere.
func scoredFlat[S any](m Machine[S]) Machine[S] {
	check := m.Check
	m.Check = func(t *T, s S) {
		t.Target(0, "flat")
		if check != nil {
			check(t, s)
		}
	}
	return m
}

// TestRunSplices checks that Run itself hands the search the choices of
// each case: at a fixed seed it finds staleToken, which only splicing
// reaches, once the machine reports a score.
func TestRunSplices(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		old := *seedFlag
		defer func() { *seedFlag = old }()
		*seedFlag = seedValue{set: true, n: 1}
		scoredFlat(staleToken()).Run(t, 1000)
		return
	}
	out, err := runChild(t, "^TestRunSplices$")
	if err == nil {
		t.Fatalf("staleToken not found in 1000 cases; output:\n%s", out)
	}
	wantAll(t, out, "rotated-out token", "shrunk failing input")
}

// TestSpliceSkipsRepeats checks that a splice that cannot change what an
// input decodes to is not proposed: copying one of two identical ops over
// the other, in an input whose decoding stopped short of its end.
func TestSpliceSkipsRepeats(t *testing.T) {
	data := make([]byte, 200) // 64 puts of an empty record, then unread bytes
	log := new(choiceLog)
	dupRecord().exec1(data, nil, log)
	rng := rand.New(rand.NewSource(1))
	for range 100 {
		if d, ok := spliceSpans(rng, data, log); ok {
			t.Fatalf("spliceSpans proposed %x, which decodes as the input does", d)
		}
	}
}

// TestSpliceSpans pins the splices made from hand-built logs holding a
// pair of spans labelled S inside ops.
func TestSpliceSpans(t *testing.T) {
	c := func(kind choiceKind, off int, bound uint64) choice {
		return choice{kind: kind, off: off, n: 1, bound: bound}
	}
	data := []byte{10, 11, 12, 13, 99} // 99 is never read
	for _, tt := range []struct {
		name    string
		choices []choice
		spans   []span
		want    [][]byte // the possible mutants, before the random tail
	}{
		{
			// Copy one S over the other, either way round, or the
			// IntN(4) starting one over the other's.
			name:    "disjoint",
			choices: []choice{c(intNChoice, 0, 4), c(byteChoice, 1, 0), c(intNChoice, 2, 4), c(intNChoice, 3, 5)},
			spans:   []span{{"Init", 0, 0, 0}, {"S", 0, 2, 1}, {"S", 2, 4, 1}},
			want:    [][]byte{{10, 11, 10, 11}, {12, 13, 12, 13}, {10, 11, 10, 13}, {12, 11, 12, 13}},
		},
		{
			// Repeat the part of the outer S before the inner one,
			// or copy one adjacent IntN(4) over the other.
			name:    "nested",
			choices: []choice{c(intNChoice, 0, 4), c(intNChoice, 1, 4), c(byteChoice, 2, 0), c(intNChoice, 3, 5)},
			spans:   []span{{"Init", 0, 0, 0}, {"S", 0, 4, 1}, {"S", 1, 3, 2}},
			want:    [][]byte{{10, 10, 11, 12, 13}, {10, 10, 12, 13}, {11, 11, 12, 13}},
		},
		{
			// Two S that start with different draws, as two Maps of
			// different generators do, decode differently.
			name:    "unlike",
			choices: []choice{c(intNChoice, 0, 4), c(byteChoice, 1, 0), c(intNChoice, 2, 6), c(intNChoice, 3, 5)},
			spans:   []span{{"Init", 0, 0, 0}, {"S", 0, 2, 1}, {"S", 2, 4, 1}},
		},
		{
			// An inner S starting where the outer one does has no
			// part of the outer before it to repeat.
			name:    "nested at start",
			choices: []choice{c(intNChoice, 0, 4), c(byteChoice, 1, 0), c(intNChoice, 2, 6), c(intNChoice, 3, 5)},
			spans:   []span{{"Init", 0, 0, 0}, {"S", 0, 2, 1}, {"S", 0, 1, 2}},
		},
	} {
		log := &choiceLog{choices: tt.choices, spans: tt.spans}
		rng := rand.New(rand.NewSource(1))
		seen := make([]bool, len(tt.want))
		for range 200 {
			d, ok := spliceSpans(rng, data, log)
			if len(tt.want) == 0 {
				if ok {
					t.Fatalf("%s: spliceSpans = %v, want nothing", tt.name, d)
				}
				continue
			}
			if !ok {
				t.Fatalf("%s: spliceSpans found nothing to splice", tt.name)
			}
			i := slices.IndexFunc(tt.want, func(w []byte) bool { return bytes.HasPrefix(d, w) })
			if i < 0 {
				t.Fatalf("%s: spliceSpans = %v, want one of %v followed by random bytes", tt.name, d, tt.want)
			}
			seen[i] = true
		}
		if slices.Contains(seen, false) {
			t.Errorf("%s: in 200 splices, saw only %v of %v", tt.name, seen, tt.want)
		}
	}
}

// TestRunSplicesAfterFailure checks that the cases Run tries after its
// first failure, under -fuzztape.failures=all, still hand the search
// their choices: a scored staleToken, which only splicing reaches, with
// an op that fails first and often.
func TestRunSplicesAfterFailure(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		old := *seedFlag
		defer func() { *seedFlag = old }()
		*seedFlag = seedValue{set: true, n: 1}
		defer func(all bool) { failuresFlag.all = all }(failuresFlag.all)
		failuresFlag.all = true
		m := staleToken()
		m.Ops = append(m.Ops, NewOp("oops", IntRange(0, 99), func(t *T, _ *session, v int) {
			if v == 0 {
				t.Fatalf("oops")
			}
		}))
		scoredFlat(m).Run(t, 1000)
		return
	}
	out, err := runChild(t, "^TestRunSplicesAfterFailure$")
	if err == nil {
		t.Fatalf("no failure in 1000 cases; output:\n%s", out)
	}
	wantAll(t, out, "oops", "rotated-out token")
}

// TestRegionsDecodeAlike checks that the members of each group start
// with a choice of one kind and bound, and that none holds the choice
// selecting an op. An op's selector is an IntN over the ops its When
// guards enable, so the same bytes copied to a step with other ops
// enabled select another op, or read another width.
func TestRegionsDecodeAlike(t *testing.T) {
	m := staleToken()
	rng := rand.New(rand.NewSource(1))
	for range 200 {
		data := make([]byte, 16+rng.Intn(496))
		rng.Read(data)
		log := new(choiceLog)
		m.exec1(data, nil, log)
		at := map[int]choice{}
		for _, c := range log.choices {
			at[c.off] = c
		}
		selector := map[int]bool{}
		for k, s := range log.spans {
			if k > 0 && s.depth == 0 && s.start < s.end {
				selector[log.choices[s.start].off] = true
			}
		}
		for _, g := range regions(log) {
			first := at[g[0].start]
			for _, r := range g {
				c := at[r.start]
				if c.kind != first.kind || c.bound != first.bound {
					t.Fatalf("group %v starts with %v(%d) and %v(%d)", g, first.kind, first.bound, c.kind, c.bound)
				}
				for off := range selector {
					if r.start <= off && off < r.end {
						t.Fatalf("group %v: region %v holds the op selector at %d", g, r, off)
					}
				}
			}
		}
	}
}

func TestTSpanShrinksToExactStepCount(t *testing.T) {
	var lastSteps int
	m := Machine[struct{}]{
		Init: func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{
			{Name: "nested", Apply: func(ft *T, _ struct{}) {
				open, locked, bal, steps := false, false, 0, 0
				for range 20 {
					if ft.Done() {
						break
					}
					ft.Span("step", func() {
						steps++
						lastSteps = steps
						switch ft.IntN(3) {
						case 0:
							open = true
						case 1:
							if !open {
								return
							}
							amt := 1 + ft.IntN(20)
							bal += amt
							if locked && bal >= 15 {
								ft.Fatalf("locked deposit bal=%d", bal)
							}
						case 2:
							if open && bal >= 10 {
								locked = true
							}
						}
					})
				}
			}},
		},
		MaxOps: 1,
	}
	// Prefix with 5 redundant open steps and 2 redundant middle open steps
	// around the 4 required steps: open, deposit(10), lock, deposit(5).
	raw := []byte{
		0,             // op 0
		0, 0, 0, 0, 0, // 5 redundant leading open steps
		0,                            // step 1: open
		0,                            // redundant open
		1, 4, 9, 0, 0, 0, 0, 0, 0, 0, // step 2: deposit(10)
		0,                            // redundant open
		2,                            // step 3: lock
		1, 4, 4, 0, 0, 0, 0, 0, 0, 0, // step 4: deposit(5) -> bal=15
	}
	res := m.Exec(raw)
	if res.Failure == nil {
		t.Fatalf("expected raw input to fail")
	}
	if lastSteps != 11 {
		t.Fatalf("raw steps = %d, want 11", lastSteps)
	}
	shrunk, _ := m.shrink(t, raw, res.Failure, nil)
	if m.Exec(shrunk).Failure == nil {
		t.Fatalf("shrunk input %x no longer fails", shrunk)
	}
	if lastSteps != 4 {
		t.Fatalf("shrunk steps = %d, want exact 4 (raw=%d bytes, shrunk=%d bytes: %x)", lastSteps, len(raw), len(shrunk), shrunk)
	}
}

// TestNoSpliceRejectedOrStateless checks that span splicing is skipped for
// stateless (MaxOps == 1) machines and for rejected cases where no op applied.
func TestNoSpliceRejectedOrStateless(t *testing.T) {
	t.Run("stateless-maxops1", func(t *testing.T) {
		g := IntRange(0, 1000)
		m := Machine[struct{}]{
			MaxOps: 1,
			Init:   func(*T) struct{} { return struct{}{} },
			Ops: []Op[struct{}]{{
				Name: "prop",
				Apply: func(ft *T, _ struct{}) {
					_, _, _ = g(ft.Tape), g(ft.Tape), g(ft.Tape)
				},
			}},
		}
		s := newSearch(1, 100)
		s.maxOps = m.MaxOps
		mutants := 0
		hunt(s, 100, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
			if !s.random {
				mutants++
			}
			log := new(choiceLog)
			r := m.exec1(data, nil, log)
			if !r.hasApplied() {
				log = nil
			}
			return r.targets, log, true, true
		})
		if mutants > 0 {
			t.Fatalf("MaxOps=1 stateless machine produced %d span mutants; want 0", mutants)
		}
	})
	t.Run("rejected-stateful", func(t *testing.T) {
		// A search that splices from the first case, as a steered one
		// does, still makes no span mutant of a case where no op applied.
		m := Machine[struct{}]{
			MaxOps: 10,
			Init:   func(*T) struct{} { return struct{}{} },
			Ops: []Op[struct{}]{{
				Name: "reject",
				Apply: func(ft *T, _ struct{}) {
					_, _ = ft.Uint64(), ft.Uint64()
					ft.Rejectf("always rejected")
				},
			}},
		}
		s := newSearch(1, 100)
		s.maxOps = m.MaxOps
		s.spliceAlways = true
		mutants := 0
		hunt(s, 100, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
			if !s.random {
				mutants++
			}
			log := new(choiceLog)
			r := m.exec1(data, nil, log)
			if !r.hasApplied() {
				log = nil
			}
			return r.targets, log, true, true
		})
		if mutants > 0 {
			t.Fatalf("rejected stateful cases produced %d span mutants; want 0", mutants)
		}
	})
}
