package fuzztape

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tmc/fuzztape/internal/guidance"
)

// Coverage guidance.
//
// When the test binary was compiled with -gcflags=<pkgs>=-d=libfuzzer,
// the compiler gives every edge in those packages an 8-bit counter, and
// sancov.go reads them. Machine.Run then keeps each passing case that
// reached an edge no earlier case did, and spends part of its budget on
// mutants of those cases. A binary built with -cover but no counters
// (sancov.go compiled out) falls back to testing.Coverage, which rises
// exactly when a case covers a new statement.
//
// Guidance only chooses which inputs to try. It never changes how an
// input decodes: replaying a saved input and shrinking a failing one
// read no counters, so a failure found by a guided run replays, and
// shrinks, the same in a plain build.

// The guide's view of the build. Tests replace these.
var (
	edgeCounters   = sancovCounters
	countersLinked = sancovLinked
	coverMode      = testing.CoverMode
	coverage       = testing.Coverage
)

// guideToken is held by the Run that is using the process's counters.
// The counters are global, so two Runs at once would read each other's
// edges; the second runs unguided.
var guideToken atomic.Bool

// testHookGuideRead, if non-nil, is called on every read of the counters.
var testHookGuideRead func()

// testHookGuideNext, if non-nil, replaces the guide's choice of input.
var testHookGuideNext func() ([]byte, bool)

// A guide directs Run's search toward inputs that reach new code.
type guide struct {
	counters []byte  // edge counters; nil when guided by coverage or features alone
	cov      bool    // guided by testing.Coverage
	token    bool    // holds guideToken
	seen     []byte  // per counter, 1 once some case hit it
	flaky    []byte  // per counter, 1 if it changed between identical runs
	masked   int     // number of flaky counters
	edges    int     // distinct unmasked edges seen
	cover    float64 // the last testing.Coverage

	rng    *rand.Rand
	corpus []scored  // passing inputs that reached new code, in order
	queue  [][]byte  // comparison mutants, waiting their turn in next
	cmp    *cmpGuide // nil unless the comparison overlay is linked
	turns  int       // calls to next

	proposed int // inputs the proposal function queued

	feats map[uint64]bool // features reported by passing cases
	kinds map[string]int  // distinct features per kind, for census
	full  map[string]bool // kinds that reported a key past maxFeaturesPerKind

	cases    int  // cases observed
	admitted int  // cases kept for reaching new code
	fresh    bool // whether end kept the last case
	gcflags  string

	// small, set for a Run of fewer than guideMinBudget cases, holds the
	// guide back (see next); half is the call from which it may offer.
	small bool
	half  int
}

// guideMinBudget is the fewest cases a Run needs for the guide to offer
// inputs at its full share. A smaller Run spends its first half on the
// search's own random inputs, which find most of the bugs a small budget
// can find, and its second half offers comparison mutants only, at their
// one call in cmpShare: mutants of kept inputs need more cases than it has
// to pay for the random ones they displace. Hegel likewise runs its
// optimizer only once, halfway, below a budget of 1000 (libhegel
// targeting.rs, INTERLEAVED_TARGETING_MIN_BUDGET).
const guideMinBudget = 500

// limit sets the guide up for a Run of iters cases.
func (g *guide) limit(iters int) {
	g.small = iters < guideMinBudget
	g.half = iters / 2
}

// guideSalt separates the guide's random stream from the case stream.
const guideSalt = 0x6c1de5a7

// newGuide returns the guide a Run with seed should use, or nil, with a
// line to log saying why guidance is off when the build asked for it.
// exec runs an input without reporting to the test; newGuide runs a
// calibration input through it to find edges that vary between
// identical runs.
func newGuide(seed int64, exec func([]byte)) (g *guide, why string) {
	gcflags, requested := guidanceRequested()
	counters := edgeCounters()
	fallback := len(counters) == 0 && !countersLinked && coverMode() != ""
	if len(counters) == 0 && !fallback {
		switch {
		case !requested:
			return nil, ""
		case !countersLinked:
			return nil, fmt.Sprintf("fuzztape: built with -d=libfuzzer, but this fuzztape reads edge counters only on %s, not %s; running unguided", guidance.Versions, runtime.Version())
		}
		return nil, fmt.Sprintf("fuzztape: built with -gcflags=%s, but no edge counters are linked: the instrumented code was inlined into an uninstrumented package, or nothing instrumented is reachable; running unguided. Instrument the test's own package too, e.g. -gcflags=<module>/...=-d=libfuzzer", gcflags)
	}
	if !guideToken.CompareAndSwap(false, true) {
		return nil, "fuzztape: another Run in this process is using the edge counters (t.Parallel?); counters are process-wide, so this Run runs unguided"
	}
	if engineInstrumented(counters) {
		guideToken.Store(false)
		return nil, selfInstrumented(gcflags)
	}
	g = newFeatureGuide(seed)
	g.token = true
	g.gcflags = gcflags
	if fallback {
		g.cov = true
		g.cover = coverage()
		return g, ""
	}
	g.counters = counters
	g.seen = make([]byte, len(counters))
	g.flaky = make([]byte, len(counters))
	g.cmp = &cmpGuide{seen: make(map[uint64]bool)}
	g.calibrate(exec)
	if g.cmp.recorded == 0 {
		// No comparison reached the hooks: the build has no overlay.
		g.cmp = nil
	}
	return g, ""
}

// newFeatureGuide returns a guide that reads no counters, for a Run
// guided only by T.Feature and the proposal function. Features are per Run, not
// per process, so it does not take guideToken.
func newFeatureGuide(seed int64) *guide {
	return &guide{
		rng:   rand.New(rand.NewSource(seed ^ guideSalt)),
		feats: make(map[uint64]bool),
		kinds: make(map[string]int),
		full:  make(map[string]bool),
	}
}

// selfInstrumented returns the line newGuide logs when fuzztape's own
// code is instrumented. With no -d=libfuzzer in the recorded -gcflags,
// go test -fuzz did it, which instruments every package for its own
// engine; that is no mistake to point out.
func selfInstrumented(gcflags string) string {
	if !strings.Contains(gcflags, "-d=libfuzzer") {
		return "fuzztape: fuzztape's own code is instrumented, as go test -fuzz does; running unguided"
	}
	return fmt.Sprintf("fuzztape: fuzztape's own code is instrumented (-gcflags=%s), so its counters would follow the search, not the system under test; running unguided. Instrument only your module's packages, e.g. -gcflags=<module>/...=-d=libfuzzer", gcflags)
}

// release lets another Run guide.
func (g *guide) release() {
	if g.token {
		guideToken.Store(false)
	}
}

// calibrate runs one random input three times. The first run's edges
// include one-time initialization; any counter that differs between the
// other two depends on something besides the input — goroutine
// scheduling, map order, timers — and is masked, as AFL does. Every edge
// calibration reached counts as seen, so it is not new to the first case.
func (g *guide) calibrate(exec func([]byte)) {
	data := make([]byte, 256)
	g.rng.Read(data)
	var runs [3][]byte
	for i := range runs {
		g.begin()
		exec(slices.Clone(data))
		runs[i] = slices.Clone(g.read())
		g.cmp.mutants(nil, nil, stopCmp(), false)
	}
	for i := range g.counters {
		if (runs[1][i] == 0) != (runs[2][i] == 0) {
			g.flaky[i] = 1
			g.masked++
		}
	}
	for _, r := range runs {
		g.novel(r)
	}
}

// begin prepares to observe one input.
func (g *guide) begin() {
	if g.counters != nil {
		clear(g.counters)
	}
	if g.cmp != nil {
		startCmp()
	}
}

// read returns the counters as the last input left them.
func (g *guide) read() []byte {
	if testHookGuideRead != nil {
		testHookGuideRead()
	}
	return g.counters
}

// novel records the edges hit in counters and returns how many are new.
func (g *guide) novel(counters []byte) int {
	n := 0
	for i, c := range counters {
		if c != 0 && g.seen[i] == 0 && g.flaky[i] == 0 {
			g.seen[i] = 1
			n++
		}
	}
	g.edges += n
	return n
}

// end observes the input begin prepared for: data, which decoded to log,
// and passed if ok. A failing input is not read: Run is about to shrink
// it, and the counters guide only the search.
func (g *guide) end(data []byte, log *choiceLog, ok bool) {
	var tr cmpTrace
	if g.cmp != nil {
		tr = stopCmp()
	}
	if !ok {
		return
	}
	g.cases++
	var fresh bool
	switch {
	case g.cov:
		if testHookGuideRead != nil {
			testHookGuideRead()
		}
		c := coverage()
		fresh = c > g.cover
		g.cover = max(g.cover, c)
	case g.counters != nil:
		fresh = g.novel(g.read()) > 0
	}
	if log != nil && log.feats != nil && g.novelFeatures(log.feats) > 0 {
		fresh = true
	}
	if g.cmp != nil {
		var m [][]byte
		m, fresh = g.cmp.mutants(data, log, tr, fresh)
		if fresh {
			g.queue = append(m, g.queue...)
		} else {
			g.queue = append(g.queue, m...)
		}
		g.queue = g.queue[:min(len(g.queue), 4*maxCmpMutants)]
	}
	g.fresh = fresh
	if !fresh {
		return
	}
	g.admitted++
	if log != nil {
		if used := log.consumed(); used > 0 && used < len(data) {
			data = data[:used]
		}
	}
	e := scored{data: slices.Clone(data), log: log.clone()}
	if len(g.corpus) < maxGuideCorpus {
		g.corpus = append(g.corpus, e)
	} else {
		g.corpus[g.rng.Intn(len(g.corpus))] = e
	}
}

const maxGuideCorpus = 256

// maxFeaturesPerKind bounds the distinct features the guide records of
// one kind. A kind with open-ended keys would otherwise admit nearly
// every input and crowd the corpus; past the cap its new keys are not
// new, and the census says the kind is full.
const maxFeaturesPerKind = 1024

// novelFeatures records the features in l and returns how many are new.
func (g *guide) novelFeatures(l *featureLog) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, f := range l.fs {
		h := f.hash()
		if g.feats[h] {
			continue
		}
		if g.kinds[f.kind] >= maxFeaturesPerKind {
			g.full[f.kind] = true
			continue
		}
		g.feats[h] = true
		g.kinds[f.kind]++
		n++
	}
	return n
}

// propose queues inputs the proposal function returned from base, alongside
// the comparison mutants: next serves both on the same share of its
// calls. Proposals made from an input kept as new go to the front, as
// comparison mutants of one do; the rest wait at the back, and are
// dropped while the queue is full. A proposal equal to base is dropped:
// it would run base again, and be proposed again when it passed.
func (g *guide) propose(base []byte, proposals [][]byte, fresh bool) {
	var in [][]byte
	for _, d := range proposals {
		if len(in) == maxProposals {
			break
		}
		if len(d) > maxMutant {
			d = d[:maxMutant]
		}
		if !bytes.Equal(d, base) {
			in = append(in, d)
		}
	}
	limit := 4 * maxCmpMutants
	if fresh {
		g.queue = append(slices.Clip(in), g.queue...)
		g.proposed += min(len(in), limit)
	} else {
		n := max(0, min(len(in), limit-len(g.queue)))
		g.queue = append(g.queue, in[:n]...)
		g.proposed += n
	}
	g.queue = g.queue[:min(len(g.queue), limit)]
}

// cmpShare bounds the comparison mutants' share of the guide's inputs:
// next serves one on at most one call in cmpShare. Every passing case can
// queue more of them, so without a bound they would take every case.
const cmpShare = 4

// next returns an input derived from one that reached new code, or false
// to let the search draw one of its own: on one call in cmpShare, a
// queued comparison mutant if there is one, and otherwise, half the time,
// a mutant of a kept input, favoring recent ones, which reached the
// deepest states so far. A small Run's guide offers less; see
// guideMinBudget.
func (g *guide) next() ([]byte, bool) {
	if testHookGuideNext != nil {
		return testHookGuideNext()
	}
	turn := g.turns
	g.turns++
	if g.small {
		if len(g.queue) > 0 && turn >= g.half && turn%cmpShare == 0 {
			d := g.queue[0]
			g.queue = g.queue[1:]
			return d, true
		}
		return nil, false
	}
	if len(g.queue) > 0 && turn%cmpShare == 0 {
		d := g.queue[0]
		g.queue = g.queue[1:]
		return d, true
	}
	if len(g.corpus) == 0 || g.rng.Intn(2) == 0 {
		return nil, false
	}
	e := g.corpus[g.rng.Intn(len(g.corpus))]
	if g.rng.Intn(2) == 0 {
		e = g.corpus[len(g.corpus)-1-g.rng.Intn(min(4, len(g.corpus)))]
	}
	switch g.rng.Intn(4) {
	case 0:
		return extendTail(g.rng, e.data, e.log), true
	case 1:
		if d, ok := spliceSpans(g.rng, e.data, e.log); ok {
			return d, true
		}
	case 2:
		if d, ok := mutateChoice(g.rng, e.data, e.log); ok {
			return d, true
		}
	}
	return mutate(g.rng, e.data), true
}

// extendTail keeps data up to the start of one of its ops and appends
// fresh random bytes, so an op sequence that reached a new state goes on
// from there with different ops.
func extendTail(rng *rand.Rand, data []byte, log *choiceLog) []byte {
	cut := len(data)
	if log != nil {
		var starts []int
		for k, s := range log.spans {
			if s.depth == 0 && !(k == 0 && s.label == "Init") && s.start < len(log.choices) {
				starts = append(starts, log.choices[s.start].off)
			}
		}
		if len(starts) > 0 && rng.Intn(2) == 0 {
			cut = min(cut, starts[len(starts)/2+rng.Intn(len(starts)-len(starts)/2)])
		}
	}
	tail := make([]byte, 8+rng.Intn(128))
	rng.Read(tail)
	out := slices.Concat(data[:cut], tail)
	if len(out) > maxMutant {
		out = out[:maxMutant]
	}
	return out
}

// String describes the guidance for the seed line.
func (g *guide) String() string {
	var b strings.Builder
	switch {
	case g.cov:
		fmt.Fprintf(&b, "-cover, %s", runtime.Version())
	case g.counters != nil:
		fmt.Fprintf(&b, "sancov %d edges, %s", len(g.counters), runtime.Version())
	default:
		b.WriteString("features")
	}
	if g.cmp != nil {
		b.WriteString(", comparisons")
	}
	return b.String()
}

// census returns the line Run logs after its cases: how much guidance did.
func (g *guide) census() string {
	share := 0.0
	if g.cases > 0 {
		share = 100 * float64(g.admitted) / float64(g.cases)
	}
	s := fmt.Sprintf("fuzztape: guidance: %d of %d passing cases (%.1f%%) kept for reaching new code", g.admitted, g.cases, share)
	switch {
	case g.cov:
		s += fmt.Sprintf("; statement coverage %.1f%%", 100*g.cover)
	case g.counters != nil:
		s += fmt.Sprintf("; %d of %d edges seen, %d masked as flaky (%.1f%%)", g.edges, len(g.counters), g.masked, 100*float64(g.masked)/float64(len(g.counters)))
	}
	if g.cmp != nil {
		s += fmt.Sprintf("; %d comparison mutants", g.cmp.made)
	}
	if len(g.kinds) > 0 {
		kinds := slices.Sorted(maps.Keys(g.kinds))
		for i, k := range kinds {
			kinds[i] = fmt.Sprintf("%d %q", g.kinds[k], k)
			if g.full[k] {
				kinds[i] += " (full)"
			}
		}
		s += "; features " + strings.Join(kinds, ", ")
	}
	if g.proposed > 0 {
		s += fmt.Sprintf("; %d proposed inputs", g.proposed)
	}
	return s
}

// rerun returns the command that reruns the guided search for name and
// seed: it must rebuild with the same flags, or it runs a different
// search. A build with comparisons had an -overlay, which build
// information does not record, so its rerun is fuzztape test, which
// writes the overlay again. Build information records only the last
// -gcflags flag, so a build given several may not know its own.
func (g *guide) rerun(name string, seed int64) string {
	cmd := rerun(name, seed)
	switch {
	case g.cov:
		return strings.Replace(cmd, "go test ", "go test -cover ", 1)
	case g.counters == nil:
		return cmd
	case g.cmp != nil:
		return strings.Replace(cmd, "go test ", "fuzztape test ", 1)
	case g.gcflags == "":
		return strings.Replace(cmd, "go test ", "go test -gcflags=<as built> ", 1)
	}
	return strings.Replace(cmd, "go test ", "go test -gcflags='"+g.gcflags+"' ", 1)
}

// guidanceRequested reports whether the binary was compiled with
// -d=libfuzzer, and the -gcflags that asked for it.
var guidanceRequested = sync.OnceValues(func() (string, bool) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}
	for _, s := range info.Settings {
		if s.Key == "-gcflags" && strings.Contains(s.Value, "-d=libfuzzer") {
			return s.Value, true
		}
	}
	return "", false
})

// engineInstrumented reports whether fuzztape's own code is instrumented,
// by running enginePing between clears of counters and looking for a
// counter it moved. Each of three tries must move the same one, so a
// goroutine elsewhere hitting instrumented code does not count. With no
// counters it asks whether enginePing raises testing.Coverage instead,
// which only its first call can: the answer is computed once.
//
// Generic code is compiled into the package that instantiates it, with
// that package's flags, so Machine's methods are instrumented whenever
// the test's own package is. That is not what this detects: it detects
// the search itself — non-generic code in this package — being
// instrumented, as -gcflags=all=-d=libfuzzer does.
func engineInstrumented(counters []byte) bool {
	if counters == nil {
		return coverEngine()
	}
	var hit []int
	for try := range 3 {
		clear(counters)
		enginePing(try)
		var now []int
		for i, c := range counters {
			if c != 0 && (try == 0 || slices.Contains(hit, i)) {
				now = append(now, i)
			}
		}
		hit = now
	}
	clear(counters)
	return len(hit) > 0
}

var coverEngine = sync.OnceValue(func() bool {
	before := coverage()
	enginePing(1)
	return coverage() > before
})

// enginePing is a function of this package that does almost nothing, for
// engineInstrumented to watch.
//
//go:noinline
func enginePing(n int) int {
	if n&1 == 0 {
		return n / 2
	}
	return 3*n + 1
}
