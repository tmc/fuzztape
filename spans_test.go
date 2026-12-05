package fuzztape

import (
	"bytes"
	"math/rand"
	"os"
	"slices"
	"testing"
)

// TestSearchKeepsSeedStream checks that the random inputs a search draws
// are the stream Run drew before it spliced or steered, in order, with
// span mutants between them.
func TestSearchKeepsSeedStream(t *testing.T) {
	m := dupRecord()
	for _, seed := range []int64{1, 2, 42, -7} {
		rng := rand.New(rand.NewSource(seed))
		s := newSearch(seed, 200)
		mutants := 0
		for i := range 200 {
			got := s.next()
			if !s.random {
				mutants++
			} else {
				want := make([]byte, 16+rng.Intn(496))
				rng.Read(want)
				if !bytes.Equal(got, want) {
					t.Fatalf("seed %d case %d: random input diverged from the unsteered stream", seed, i)
				}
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
	m := queueBug(1000).machine(armOn)
	inputs := func() [][]byte {
		var out [][]byte
		s := newSearch(9, 300)
		for range 300 {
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
	// IntN(3) selecting the op and an IntN(5) length: groups of
	// put spans, SliceOf spans, and each kind of IntN.
	want := [][]region{
		{{0, 2}, {2, 4}},
		{{1, 2}, {3, 4}},
		{{0, 1}, {2, 3}},
		{{1, 2}, {3, 4}},
	}
	if got := regions(log); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("regions = %v, want %v", got, want)
	}
}

// TestSpliceReachesAgreeingValues checks, at fixed seeds, that the search
// finds bugs needing two ops to agree on a value no random input repeats.
func TestSpliceReachesAgreeingValues(t *testing.T) {
	const budget = 1000
	for _, bug := range []searchBug{newSearchBug("staleToken", staleToken()), newSearchBug("dupRecord", dupRecord())} {
		for _, seed := range []int64{1, 2, 3} {
			if n := bug.cases(seed, budget); n == 0 {
				t.Errorf("%s seed %d: not found in %d cases", bug.name, seed, budget)
			}
		}
	}
}

// TestRunSplices checks that Run itself hands the search the choices of
// each case: at a fixed seed it finds staleToken, which only splicing
// reaches.
func TestRunSplices(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		old := *seedFlag
		defer func() { *seedFlag = old }()
		*seedFlag = seedValue{set: true, n: 1}
		staleToken().Run(t, 1000)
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

// TestSpliceSpans pins the two splices on hand-built logs in which one
// group, a pair of spans labelled S, can be spliced: the choices are of
// distinct kinds or bounds, so no choice has a partner.
func TestSpliceSpans(t *testing.T) {
	choices := []choice{
		{kind: intNChoice, off: 0, n: 1, bound: 3},
		{kind: intNChoice, off: 1, n: 1, bound: 4},
		{kind: byteChoice, off: 2, n: 1},
		{kind: intNChoice, off: 3, n: 1, bound: 5},
	}
	data := []byte{10, 11, 12, 13, 99} // 99 is never read
	for _, tt := range []struct {
		name  string
		spans []span
		want  [][]byte // the possible mutants, before the random tail
	}{
		{
			// Copy one S over the other, either way round.
			name:  "disjoint",
			spans: []span{{"Init", 0, 0, 0}, {"S", 0, 1, 0}, {"S", 2, 4, 0}},
			want:  [][]byte{{10, 11, 10}, {12, 13, 11, 12, 13}},
		},
		{
			// Repeat the part of the outer S before the inner one.
			name:  "nested",
			spans: []span{{"Init", 0, 0, 0}, {"S", 0, 4, 0}, {"S", 1, 3, 1}},
			want:  [][]byte{{10, 10, 11, 12, 13}},
		},
	} {
		log := &choiceLog{choices: choices, spans: tt.spans}
		rng := rand.New(rand.NewSource(1))
		seen := make([]bool, len(tt.want))
		for range 50 {
			d, ok := spliceSpans(rng, data, log)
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
			t.Errorf("%s: in 50 splices, saw only %v of %v", tt.name, seen, tt.want)
		}
	}
}
