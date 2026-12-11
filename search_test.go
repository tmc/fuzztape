package fuzztape

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// featureMachine fails once a case reaches stage want, which takes
// steps drawing each stage's key, one of 64, in turn. With report set it
// reports each stage reached with T.Feature.
func featureMachine(want int, report bool) Machine[*int] {
	return Machine[*int]{
		Name: "featurestage",
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			{Name: "step", Apply: func(t *T, s *int) {
				if t.IntN(64) == (*s*37+11)%64 {
					*s++
					if report {
						t.Feature("stage", uint64(*s))
					}
				}
			}},
			{Name: "reset", Apply: func(t *T, s *int) { *s = 0 }},
		},
		Check: func(t *T, s *int) {
			if *s >= want {
				t.Fatalf("reached stage %d", *s)
			}
		},
		Health: Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1, AllowUnapplied: []string{"*"}},
	}
}

// TestFeatureGuidesRun checks that features guide a Run in a plain
// build: the first input to report one starts guidance, inputs that
// report new features are kept, and the census counts them by kind.
// Without T.Feature the same Run is unguided. (That features find more
// is measured on the MC/DC target.)
func TestFeatureGuidesRun(t *testing.T) {
	const want, budget = 1000, 600
	if s := os.Getenv("FUZZTAPE_GUIDE"); strings.HasPrefix(s, "feature") {
		t.Chdir(t.TempDir())
		featureMachine(want, s == "feature-on").Run(t, budget)
		return
	}
	out, ok := guideChild(t, "TestFeatureGuidesRun", "feature-on", "-fuzztape.seed=1")
	if !ok {
		t.Fatalf("child failed:\n%s", out)
	}
	for _, re := range []string{
		`fuzztape: case[0-9]+ reported a feature; guided by features from here`,
		`fuzztape: guidance: [1-9][0-9]* of [0-9]+ passing cases \([0-9.]+%\) kept for reaching new code; features [1-9][0-9]* "stage"`,
	} {
		if !regexp.MustCompile(re).MatchString(out) {
			t.Errorf("output does not match %s:\n%s", re, out)
		}
	}
	out, ok = guideChild(t, "TestFeatureGuidesRun", "feature-off", "-fuzztape.seed=1")
	if !ok {
		t.Fatalf("child failed:\n%s", out)
	}
	if strings.Contains(out, "guid") {
		t.Errorf("Run without features was guided:\n%s", out)
	}
}

// TestGuideFeatureNovelty checks that the guide keeps an input for a
// feature it has not seen, of any kind, and not for one it has.
func TestGuideFeatureNovelty(t *testing.T) {
	g := newFeatureGuide(1)
	var fl featureLog
	log := &choiceLog{feats: &fl}
	steps := []struct {
		fs   []feature
		kept bool
	}{
		{nil, false},
		{[]feature{{"a", 1}}, true},
		{[]feature{{"a", 1}, {"a", 1}}, false},
		{[]feature{{"b", 1}}, true},
		{[]feature{{"a", 1}, {"a", 2}}, true},
		{[]feature{{"b", 1}, {"a", 2}}, false},
	}
	for i, st := range steps {
		fl.reset()
		for _, f := range st.fs {
			fl.add(f.kind, f.key)
		}
		g.begin()
		g.end([]byte{byte(i)}, log, true)
		if g.fresh != st.kept {
			t.Errorf("step %d %v: kept = %v, want %v", i, st.fs, g.fresh, st.kept)
		}
	}
	if g.admitted != 3 || len(g.corpus) != 3 || g.kinds["a"] != 2 || g.kinds["b"] != 1 {
		t.Errorf("admitted %d, corpus %d, kinds %v; want 3, 3, a:2 b:1", g.admitted, len(g.corpus), g.kinds)
	}
}

// TestGuideFeatureCap checks that one kind with open-ended keys stops
// keeping inputs at maxFeaturesPerKind, while other kinds still do.
func TestGuideFeatureCap(t *testing.T) {
	g := newFeatureGuide(1)
	var fl featureLog
	log := &choiceLog{feats: &fl}
	run := func(f feature) bool {
		fl.reset()
		fl.add(f.kind, f.key)
		g.begin()
		g.end([]byte{byte(f.key)}, log, true)
		return g.fresh
	}
	for i := range maxFeaturesPerKind {
		if !run(feature{"path", uint64(i)}) {
			t.Fatalf("key %d of %d not kept", i, maxFeaturesPerKind)
		}
	}
	if run(feature{"path", maxFeaturesPerKind}) {
		t.Errorf("key past the cap kept")
	}
	if !run(feature{"stage", 0}) {
		t.Errorf("another kind's first key not kept after the cap")
	}
	if g.kinds["path"] != maxFeaturesPerKind {
		t.Errorf("kinds[path] = %d, want %d", g.kinds["path"], maxFeaturesPerKind)
	}
	if c := g.census(); !strings.Contains(c, `"path" (full)`) || strings.Contains(c, `"stage" (full)`) {
		t.Errorf("census = %q, want path marked full and stage not", c)
	}
}

// TestFeatureOnlyInSearch checks that T.Feature does nothing outside
// Run's search: under Exec it neither panics nor records.
func TestFeatureOnlyInSearch(t *testing.T) {
	calls := 0
	m := Machine[int]{
		Init: func(*T) int { return 0 },
		Ops: []Op[int]{{Name: "f", Apply: func(t *T, _ int) {
			calls++
			t.Feature("k", 1)
			if t.log != nil && t.log.feats != nil {
				t.Fatalf("Exec collects features")
			}
		}}},
	}
	if r := m.Exec(make([]byte, 16)); r.Failure != nil {
		t.Fatal(r.Failure.Message)
	}
	if calls == 0 {
		t.Fatal("op never ran")
	}
}

// TestFeatureHash checks that kind namespaces keys.
func TestFeatureHash(t *testing.T) {
	tests := []struct {
		a, b feature
		same bool
	}{
		{feature{"x", 1}, feature{"x", 1}, true},
		{feature{"x", 1}, feature{"y", 1}, false},
		{feature{"x", 1}, feature{"x", 2}, false},
		{feature{"", 0}, feature{"x", 0}, false},
	}
	for _, tt := range tests {
		if got := tt.a.hash() == tt.b.hash(); got != tt.same {
			t.Errorf("hash(%v) == hash(%v) is %v, want %v", tt.a, tt.b, got, tt.same)
		}
	}
}

// TestRunCleanThroughput times a clean Run with no extensions, for
// comparing builds with and without them. It logs a line benchstat
// reads. Set FUZZTAPE_BENCH_RUN=1 to run it.
func TestRunCleanThroughput(t *testing.T) {
	if os.Getenv("FUZZTAPE_BENCH_RUN") == "" {
		t.Skip("set FUZZTAPE_BENCH_RUN=1 to time a clean Run")
	}
	const cases = 20000
	inits := 0
	m := Machine[*int]{
		Init: func(*T) *int { inits++; return new(int) },
		Ops: []Op[*int]{
			{Name: "add", Apply: func(t *T, s *int) { *s += t.IntN(100) }},
			{Name: "word", Apply: func(t *T, s *int) { *s ^= int(t.Uint64() & 0xff) }},
			{Name: "str", Apply: func(t *T, s *int) { *s += len(StringASCII(8)(t.Tape)) }},
		},
		Health: Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1, AllowUnapplied: []string{"*"}},
	}
	start := time.Now()
	m.Run(t, cases)
	el := time.Since(start)
	if inits < cases {
		t.Fatalf("Run stopped after %d of %d cases", inits, cases)
	}
	fmt.Printf("BenchmarkRunClean %d %d ns/op\n", cases, el.Nanoseconds()/cases)
}

// BenchmarkFeatureOff measures T.Feature where nothing collects
// features: under Exec, replay and shrinking.
func BenchmarkFeatureOff(b *testing.B) {
	t := &T{Tape: New(nil)}
	for b.Loop() {
		t.Feature("mcdc", 42)
	}
}

// BenchmarkFeatureCase measures what the sink adds to each of Run's
// cases when nothing calls T.Feature: a reset and a check for features.
func BenchmarkFeatureCase(b *testing.B) {
	var l featureLog
	for b.Loop() {
		l.reset()
		if l.any() {
			b.Fatal("features")
		}
	}
}

// TestGuidePropose checks where proposals wait: from a kept input at
// the front, otherwise at the back, dropped while the queue is full,
// and counted only if queued.
func TestGuidePropose(t *testing.T) {
	const limit = 4 * maxCmpMutants
	mk := func(n int, b byte) [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = []byte{b}
		}
		return out
	}
	tests := []struct {
		name     string
		queued   int
		in       int
		fresh    bool
		front    byte
		back     byte
		proposed int
	}{
		{"back", 10, 5, false, 'q', 'p', 5},
		{"front", 10, 5, true, 'p', 'q', 5},
		{"full back dropped", limit, 5, false, 'q', 'q', 0},
		{"full front kept", limit, 5, true, 'p', 'q', 5},
		{"partly room", limit - 2, 5, false, 'q', 'p', 2},
		{"capped per call", 0, 2 * maxProposals, false, 'p', 'p', maxProposals},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newFeatureGuide(1)
			g.queue = mk(tt.queued, 'q')
			g.propose([]byte{'b'}, mk(tt.in, 'p'), tt.fresh)
			if len(g.queue) > limit {
				t.Fatalf("queue holds %d, over %d", len(g.queue), limit)
			}
			if f, b := g.queue[0][0], g.queue[len(g.queue)-1][0]; f != tt.front || b != tt.back {
				t.Errorf("front %c back %c, want %c %c", f, b, tt.front, tt.back)
			}
			if g.proposed != tt.proposed {
				t.Errorf("proposed = %d, want %d", g.proposed, tt.proposed)
			}
		})
	}
}

// TestGuideProposeDropsBase checks that a proposal equal to the input
// it was made from is not queued: it would run that input again.
func TestGuideProposeDropsBase(t *testing.T) {
	g := newFeatureGuide(1)
	g.propose([]byte("b"), [][]byte{[]byte("b"), []byte("bb"), []byte("b")}, false)
	if len(g.queue) != 1 || string(g.queue[0]) != "bb" || g.proposed != 1 {
		t.Errorf("queue %q, proposed %d; want [bb], 1", g.queue, g.proposed)
	}
}
