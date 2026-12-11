package fuzztape

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCounters stands in for the edge counters of an instrumented
// build: stageMachine's ops set the counter of each stage they reach.
var fakeCounters = make([]byte, 64)

// useFakeCounters makes Run guide by fakeCounters for the rest of the
// process, as if the binary were built with -d=libfuzzer.
func useFakeCounters() {
	edgeCounters = func() []byte { return fakeCounters }
	guidanceRequested = func() (string, bool) { return "example.com/m/...=-d=libfuzzer", true }
}

// stageMachine fails once a case reaches stage want, which takes the
// op "step" drawing each stage's key in turn.
func stageMachine(want int) Machine[*int] {
	return Machine[*int]{
		Name: "stage",
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			{Name: "step", Apply: func(t *T, s *int) {
				if t.IntN(4) == (*s*3+1)%4 {
					*s++
					fakeCounters[*s%len(fakeCounters)] = 1
				}
			}},
			{Name: "reset", Weight: 1, Apply: func(t *T, s *int) { *s = 0 }},
		},
		Check: func(t *T, s *int) {
			if *s >= want {
				t.Fatalf("reached stage %d", *s)
			}
		},
		Health: Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1, AllowUnapplied: []string{"*"}},
	}
}

// guideChild runs the test named run in a child process with
// FUZZTAPE_GUIDE=scenario and returns its output and whether it passed.
func guideChild(t *testing.T, run, scenario string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^" + run + "$", "-test.v"}, args...)...)
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_GUIDE="+scenario)
	b, err := cmd.CombinedOutput()
	return string(b), err == nil
}

// TestGuideNeverReadsInReplayOrShrink checks rule one of guidance: replaying
// saved inputs and shrinking a failing one read no counters. The child
// runs a guided Run that replays a saved input and then finds and shrinks
// a failure, with a hook on every counter read that panics if the read
// happens inside replaySeeds, shrink or reduce.
func TestGuideNeverReadsInReplayOrShrink(t *testing.T) {
	if os.Getenv("FUZZTAPE_GUIDE") == "replay" {
		useFakeCounters()
		testHookGuideRead = func() {
			pcs := make([]uintptr, 64)
			frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
			for {
				f, more := frames.Next()
				for _, bad := range []string{".replaySeeds", ".shrink", ".reduce"} {
					if strings.Contains(f.Function, bad) {
						panic("fuzztape: read the counters in " + f.Function)
					}
				}
				if !more {
					return
				}
			}
		}
		t.Chdir(t.TempDir())
		m := stageMachine(3)
		path, err := writeCorpusFile(m.Name, []byte{0, 0, 0, 0})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("saved %s", filepath.Base(path))
		m.Run(t, 2000)
		return
	}
	out, ok := guideChild(t, "TestGuideNeverReadsInReplayOrShrink", "replay", "-fuzztape.seed=1")
	switch {
	case ok:
		t.Fatalf("child passed; want it to find and shrink stage 3; output:\n%s", out)
	case strings.Contains(out, "read the counters in"):
		t.Fatalf("guide read the counters while replaying or shrinking:\n%s", out)
	case !regexp.MustCompile(`saved (\S+)[\s\S]*=== RUN .*/seed/`).MatchString(out):
		t.Fatalf("child replayed no saved input; output:\n%s", out)
	case !strings.Contains(out, ", guided (sancov 64 edges"):
		t.Fatalf("child ran unguided; output:\n%s", out)
	case !strings.Contains(out, "reached stage 3"):
		t.Fatalf("child did not find stage 3; output:\n%s", out)
	}
}

// TestGuidedRunLogs checks what a guided Run tells its user: a seed line
// that names the guidance and a rerun command carrying the gcflags, and
// a census of what guidance did.
func TestGuidedRunLogs(t *testing.T) {
	if os.Getenv("FUZZTAPE_GUIDE") == "logs" {
		useFakeCounters()
		stageMachine(1000).Run(t, 300)
		return
	}
	out, ok := guideChild(t, "TestGuidedRunLogs", "logs", "-fuzztape.seed=7")
	if !ok {
		t.Fatalf("child failed:\n%s", out)
	}
	for _, want := range []string{
		`fuzztape: seed 7, guided \(sancov 64 edges, go[^)]*\) \(rerun: go test -gcflags='example\.com/m/\.\.\.=-d=libfuzzer' (?:.* )?github\.com/tmc/fuzztape -run '\^TestGuidedRunLogs\$' -fuzztape\.seed=7\)`,
		`fuzztape: guidance: [1-9][0-9]* of 300 passing cases \([0-9.]+%\) kept for reaching new code; [1-9][0-9]* of 64 edges seen, 0 masked as flaky \(0\.0%\)`,
	} {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Errorf("output does not match %s:\n%s", want, out)
		}
	}
}

// TestGuidedRunsShareNoCounters checks that of two guided Runs at once,
// which would read each other's edges in the process-wide counters, one
// runs unguided and says why.
func TestGuidedRunsShareNoCounters(t *testing.T) {
	if os.Getenv("FUZZTAPE_GUIDE") == "parallel" {
		useFakeCounters()
		var start sync.WaitGroup
		start.Add(2)
		for _, name := range []string{"a", "b"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				start.Done()
				start.Wait()
				// The ops write no counter: the losing Run would race
				// with the winner's reads, as real counters do, and the
				// test is about the token, not the edges.
				m := stageMachine(1000)
				m.Ops = []Op[*int]{{Name: "nap", Apply: func(t *T, _ *int) {
					t.IntN(4)
					time.Sleep(100 * time.Microsecond)
				}}}
				m.Run(t, 300)
			})
		}
		return
	}
	out, ok := guideChild(t, "TestGuidedRunsShareNoCounters", "parallel")
	if !ok {
		t.Fatalf("child failed:\n%s", out)
	}
	guided := strings.Count(out, ", guided (")
	fellBack := strings.Count(out, "another Run in this process is using the edge counters")
	if guided != 1 || fellBack != 1 {
		t.Fatalf("%d guided Runs and %d that fell back, want 1 and 1; output:\n%s", guided, fellBack, out)
	}
}

// TestGuideMasksFlakyEdges checks calibration: a counter that changes
// between two runs of the same input is masked from novelty and counted.
func TestGuideMasksFlakyEdges(t *testing.T) {
	counters := make([]byte, 8)
	defer func(c func() []byte) { edgeCounters = c }(edgeCounters)
	edgeCounters = func() []byte { return counters }
	runs := 0
	g, why := newGuide(1, func([]byte) {
		runs++
		counters[0] = 1              // every run
		counters[1] = byte(runs % 2) // runs 1 and 3, not 2: flaky
		if runs == 1 {
			counters[2] = 1 // first run only: one-time initialization
		}
	})
	if g == nil {
		t.Fatalf("no guide: %s", why)
	}
	defer g.release()
	if runs != 3 {
		t.Errorf("calibration ran the input %d times, want 3", runs)
	}
	if g.masked != 1 || g.flaky[1] != 1 {
		t.Errorf("masked %d counters (flaky %v), want counter 1 only", g.masked, g.flaky)
	}
	if g.edges != 2 {
		t.Errorf("calibration saw %d edges, want 2 (counters 0 and 2)", g.edges)
	}
	if !strings.Contains(g.census(), "1 masked as flaky (12.5%)") {
		t.Errorf("census %q does not report the masked share", g.census())
	}
}

// TestGuideCoverFallback checks the guide past the version ceiling, where
// counters are not linked: under -cover it admits a case when
// testing.Coverage rises, and without -cover a build that asked for
// -d=libfuzzer runs unguided and names the Go version.
func TestGuideCoverFallback(t *testing.T) {
	defer func(l bool, m func() string, c func() float64, r func() (string, bool), e func() []byte) {
		countersLinked, coverMode, coverage, guidanceRequested, edgeCounters = l, m, c, r, e
	}(countersLinked, coverMode, coverage, guidanceRequested, edgeCounters)
	countersLinked = false
	edgeCounters = func() []byte { return nil }
	guidanceRequested = func() (string, bool) { return "all=-d=libfuzzer", true }

	coverMode = func() string { return "" }
	if g, why := newGuide(1, nil); g != nil || !strings.Contains(why, "only on go1.26 and go1.27, not "+runtime.Version()) {
		t.Errorf("without -cover: guide %v, why %q; want none, naming %s", g, why, runtime.Version())
	}

	cover := 0.25
	coverMode = func() string { return "set" }
	coverage = func() float64 { return cover }
	g, why := newGuide(1, nil)
	if g == nil {
		t.Fatalf("under -cover: no guide: %s", why)
	}
	defer g.release()
	g.begin()
	g.end([]byte{1}, nil, true)
	cover = 0.5
	g.begin()
	g.end([]byte{2}, nil, true)
	if g.admitted != 1 || len(g.corpus) != 1 || g.corpus[0].data[0] != 2 {
		t.Errorf("admitted %d cases, corpus %v; want only the one that raised coverage", g.admitted, g.corpus)
	}
	// Build flags such as -race or -tags follow -cover.
	rerunRE := regexp.MustCompile(`^go test -cover (?:.* )?github\.com/tmc/fuzztape -run `)
	if !strings.HasPrefix(g.String(), "-cover, ") || !rerunRE.MatchString(g.rerun("TestX", 3)) {
		t.Errorf("guide %q, rerun %q; want both to name -cover", g, g.rerun("TestX", 3))
	}
}

func TestSelfInstrumented(t *testing.T) {
	tests := []struct {
		gcflags, want string
	}{
		{"all=-d=libfuzzer", "fuzztape: fuzztape's own code is instrumented (-gcflags=all=-d=libfuzzer), so its counters"},
		{"", "fuzztape: fuzztape's own code is instrumented, as go test -fuzz does; running unguided"},
		{"example.com/m/internal=", "as go test -fuzz does"},
	}
	for _, tt := range tests {
		if got := selfInstrumented(tt.gcflags); !strings.Contains(got, tt.want) {
			t.Errorf("selfInstrumented(%q) = %q, want it to contain %q", tt.gcflags, got, tt.want)
		}
	}
}

// TestGuideComparisonShare checks that comparison mutants take at most
// one of every cmpShare inputs the guide offers, however many are queued:
// the rest go to kept inputs' mutants and the search's own random tapes.
func TestGuideComparisonShare(t *testing.T) {
	g := &guide{rng: rand.New(rand.NewSource(1)), cmp: &cmpGuide{}}
	for range 1000 {
		g.queue = append(g.queue, []byte{'q'})
	}
	served := 0
	for range 400 {
		if d, ok := g.next(); ok && string(d) == "q" {
			served++
		}
	}
	if want := 400 / cmpShare; served != want {
		t.Errorf("served %d queued mutants in 400 calls, want %d", served, want)
	}
}

// TestComparisonsTriedOnce checks that a comparison yields mutants once
// per Run: a constant comparison by site and constant, any other by site
// and both operands.
func TestComparisonsTriedOnce(t *testing.T) {
	c := &cmpGuide{}
	tr := cmpTrace{
		ints: []intCmp{
			{a: 7, b: 1, size: 8, isConst: true, pc: 10},
			{a: 3, b: 4, size: 8, pc: 11},
		},
		strs: []strCmp{{a: "x", b: "y", pc: 12}},
	}
	if got := c.untried(tr); len(got.ints) != 2 || len(got.strs) != 1 {
		t.Fatalf("first trace: untried %+v, want all of it", got)
	}
	again := cmpTrace{
		ints: []intCmp{
			{a: 7, b: 2, size: 8, isConst: true, pc: 10}, // same site and constant
			{a: 3, b: 4, size: 8, pc: 11},                // same operands
			{a: 3, b: 5, size: 8, pc: 11},                // new operands
			{a: 7, b: 1, size: 8, isConst: true, pc: 13}, // new site
		},
		strs: []strCmp{{a: "x", b: "y", pc: 12}, {a: "x", b: "z", pc: 12}},
	}
	got := c.untried(again)
	if len(got.ints) != 2 || got.ints[0].b != 5 || got.ints[1].pc != 13 || len(got.strs) != 1 || got.strs[0].b != "z" {
		t.Errorf("second trace: untried %+v, want only the new operands and the new site", got)
	}
}

// TestGuidedCasesNotInHealthCensus checks that inputs the guide supplies,
// which inherit their op selections from earlier inputs, do not count in
// the health census: a guide that offers only op a's sequences must not
// fail the Run with "b never selected".
func TestGuidedCasesNotInHealthCensus(t *testing.T) {
	if os.Getenv("FUZZTAPE_GUIDE") == "census" {
		useFakeCounters()
		testHookGuideNext = func() ([]byte, bool) { return make([]byte, 16), true }
		Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "a", Apply: func(*T, *int) {}},
				{Name: "b", Apply: func(*T, *int) {}},
			},
			MaxOps: 4,
		}.Run(t, 200)
		return
	}
	out, ok := guideChild(t, "TestGuidedCasesNotInHealthCensus", "census", "-fuzztape.seed=1")
	if !ok || strings.Contains(out, "never selected") {
		t.Fatalf("guided Run failed its health check on the guide's inputs; output:\n%s", out)
	}
	if !strings.Contains(out, ", guided (sancov 64 edges") {
		t.Fatalf("child ran unguided; output:\n%s", out)
	}
}

// TestComparisonsTriedBounded checks that the comparisons a Run has tried
// are forgotten once there are maxCmpTried of them, so memory stays bounded.
func TestComparisonsTriedBounded(t *testing.T) {
	c := &cmpGuide{}
	for i := range maxCmpTried + 100 {
		c.untried(cmpTrace{ints: []intCmp{{a: uint64(i), b: uint64(i) + 1, size: 8, pc: 1}}})
		if len(c.tried) > maxCmpTried {
			t.Fatalf("after %d comparisons, %d remembered; want at most %d", i+1, len(c.tried), maxCmpTried)
		}
	}
}

// TestGuideSmallRun checks that the guide of a Run below guideMinBudget
// offers nothing in the first half, only comparison mutants after it, at
// their one call in cmpShare, and draws nothing from its random stream.
func TestGuideSmallRun(t *testing.T) {
	const iters = 200
	g := &guide{rng: rand.New(rand.NewSource(1)), cmp: &cmpGuide{}}
	g.corpus = []scored{{data: make([]byte, 8), log: &choiceLog{}}}
	for range iters {
		g.queue = append(g.queue, []byte{'q'})
	}
	g.limit(iters)
	var early, queued, other int
	for i := range iters {
		d, ok := g.next()
		switch {
		case !ok:
		case i < iters/2:
			early++
		case string(d) == "q":
			queued++
		default:
			other++
		}
	}
	if early != 0 || other != 0 {
		t.Errorf("offered %d inputs in the first half and %d kept-input mutants; want 0 and 0", early, other)
	}
	if want := iters / 2 / cmpShare; queued != want {
		t.Errorf("served %d comparison mutants in the second half, want %d", queued, want)
	}
	if got, want := g.rng.Int63(), rand.New(rand.NewSource(1)).Int63(); got != want {
		t.Errorf("small Run's guide drew from its random stream")
	}
}
