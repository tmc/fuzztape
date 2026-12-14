package fuzztape

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tmc/fuzztape/internal/fuzzfile"
	"github.com/tmc/fuzztape/internal/steering"
)

// An Op is one operation of a stateful property test.
type Op[S any] struct {
	// Name labels the op in failure logs.
	Name string
	// Weight is the op's relative selection frequency; 0 means 1.
	// A negative Weight is an error.
	Weight int
	// When reports whether the op is currently applicable;
	// nil means always. Ops with a false When are not selected.
	When func(s S) bool
	// Apply performs the op, drawing parameters from t. An op that
	// turns out not to apply once it has drawn calls [T.Rejectf]; an op
	// that finds a violation calls [T.Fatalf] or [T.Errorf].
	//
	// A panic out of Apply — from the system under test, most often —
	// is caught and reported as a failure with its stack, so it is
	// logged, shrunk, and saved like any other. That holds only for the
	// goroutine Apply runs on: a panic on a goroutine the op started
	// still kills the test binary, as it does anywhere in Go.
	Apply func(t *T, s S)
}

// WithWeight returns a copy of op with Weight set to n. It lets an op
// returned by a constructor, such as one from package sched or faults,
// take a weight in place:
//
//	sched.StepOp[*state]("step", getSched).WithWeight(3)
func (op Op[S]) WithWeight(n int) Op[S] {
	op.Weight = n
	return op
}

// NewOp returns an op that draws one parameter with g and passes it to
// apply. The parameter is drawn once, before apply runs, which is what
// lets two implementations of the same operation — a system under test
// and a reference model — be driven with identical input.
//
// The op records no argument, so a failing input logs it by name alone.
// Use [NewRecordedOp] to log the drawn value too.
func NewOp[S, A any](name string, g Gen[A], apply func(t *T, s S, v A)) Op[S] {
	return Op[S]{
		Name:  name,
		Apply: func(t *T, s S) { apply(t, s, g(t.Tape)) },
	}
}

// NewRecordedOp returns an op that records the argument it draws with render.
// It panics if render is nil.
//
// NewOp records no argument value. That is useful for operations whose
// arguments have no stable external form, but callers that need to emit a
// history should use NewRecordedOp and choose that form explicitly.
func NewRecordedOp[S, A any](name string, g Gen[A], render func(A) string, apply func(t *T, s S, v A)) Op[S] {
	if render == nil {
		panic("fuzztape: NewRecordedOp called with nil render")
	}
	return Op[S]{
		Name: name,
		Apply: func(t *T, s S) {
			v := g(t.Tape)
			t.RecordArgs(render(v))
			apply(t, s, v)
		},
	}
}

// OpOver returns an op that applies to one element of candidates,
// chosen by the tape, and is enabled only while that set is non-empty.
//
// It replaces the pairing of a When that tests a filtered set against a
// Apply that rebuilds it, which is otherwise written out at every op
// that acts on "one of the currently eligible" things.
func OpOver[S, E any](name string, candidates func(s S) []E, apply func(t *T, s S, e E)) Op[S] {
	return Op[S]{
		Name:  name,
		When:  func(s S) bool { return len(candidates(s)) > 0 },
		Apply: func(t *T, s S) { apply(t, s, Pick(t.Tape, candidates(s))) },
	}
}

type steeringConfig = steering.Config

// A Machine describes a stateful property test: a system under test, a
// set of operations, and an invariant. Each input decodes to a bounded
// operation sequence; the invariant is checked after every applied op.
//
// A failing input is logged as its op sequence, each op with its
// arguments and the state after it, formatted with %v. Build ops with
// [NewRecordedOp], or call [T.RecordArgs], so that their arguments
// appear; [NewOp] records none. Give S a String method, so that the
// log shows the state even when S is a pointer.
type Machine[S any] struct {
	// Init returns a fresh system under test. It may draw from the
	// tape to vary the starting state; those draws precede the first
	// op's, and [Result.Splits] accounts for them.
	Init func(t *T) S
	// Ops is the operation set. It must be non-empty, and its order
	// is part of the corpus encoding: reordering ops changes how
	// previously saved inputs decode.
	Ops []Op[S]
	// Check asserts the invariant, failing with t.Fatalf. It must not
	// draw from the tape: its draws would be indistinguishable from an
	// op's and would shift how the rest of the input decodes.
	Check func(t *T, s S)
	// MaxOps bounds the ops decoded per input; 0 means 64. It is only an
	// upper bound: a sequence also ends when the input runs out, which
	// for short inputs happens well before MaxOps.
	MaxOps int
	// Name is the fuzz target name (e.g. "FuzzStreamMachine") whose
	// seed corpus under testdata/fuzz/ [Machine.Run] replays before its
	// random cases and saves shrunk failing inputs to, so a failure
	// found by either mode becomes a seed input replayed by both.
	//
	// If Name is empty, Run uses the test's name instead, with '/', '%',
	// '#' and the characters some file systems reject written as %XX:
	// TestX/sub saves under testdata/fuzz/TestX%2Fsub. A second Run on
	// the same test that also leaves Name empty uses TestX#2, a third
	// TestX#3, and so on. Every test, subtest and Run call thus keeps
	// its own corpus, which go test -fuzz does not read; set Name to a
	// fuzz target's name to share one with it.
	Name string
	// Bubble runs each input's op sequence inside a testing/synctest
	// bubble: time is virtual, and the bubble's exit check reports any
	// goroutine the sequence left durably blocked, making every case a
	// goroutine-leak check. Ops must not depend on real time or on
	// goroutines started outside the bubble.
	//
	// Init runs inside the bubble, so a goroutine it starts must be
	// stopped inside the bubble too — by an op, or by a cleanup Init
	// registers with [T.Cleanup], which the bubble runs before its exit
	// check. A goroutine stopped on the outer test's cleanup is still
	// blocked at exit and fails every case.
	//
	// A leak is reported with the stacks of the goroutines left blocked,
	// and shrinks like any other failure. The goroutines themselves stay
	// blocked for the rest of the run, in a bubble nothing else can
	// reach.
	Bubble bool
	// Stall bounds how long a run may complete no input before it is
	// reported as wedged and the process aborted. Zero means 30
	// seconds; a negative value disables the check.
	//
	// It applies only under Bubble and only to [Machine.Run], and
	// covers the one stall a bubble cannot report itself: a goroutine
	// blocked on something outside the bubble is not durably blocked,
	// so the bubble neither quiesces nor trips the runtime's deadlock
	// check, and the run hangs until go test times out. A goroutine
	// blocked inside the bubble never reaches this, being caught the
	// moment it happens. [Machine.Fuzz] is supervised by the fuzzing
	// engine instead.
	Stall time.Duration
	// Health configures the checks Run makes after its random cases
	// pass, which fail a machine that passes by testing almost nothing.
	// The zero value enables them all; see [Health].
	Health Health
	// OnFailure, if non-nil, is called by [Machine.Run] for each failure
	// it reports, with the shrunk failing input and the [Result] of
	// executing it, after the input is saved and before Run fails the
	// test. Use it to turn the input into something to keep, such as a
	// regression test written with the repro package or a script that
	// replays it outside the machine.
	//
	// If the test's deadline leaves no time to execute the input again,
	// r is the zero Result. [Machine.Fuzz] does not call OnFailure:
	// go test minimizes and saves its own failures.
	OnFailure func(t *testing.T, data []byte, r Result)
	// OnExec, if non-nil, is called after each input executed by
	// [Machine.Run], [Machine.Fuzz] or [Machine.Replay]. This includes
	// seed and token replays and every attempt Run makes to shrink a
	// failure. See [Record.State] for when snapshots are available.
	//
	// OnExec must not modify data or r. Copy any data you keep.
	// [Machine.Exec], [Machine.ExecTest] and [Machine.Shrink] do not
	// call OnExec.
	OnExec func(data []byte, r Result)
	steeringConfig
}

// validate checks that m's configuration is well-formed before executing
// inputs against it.
func (m Machine[S]) validate() error {
	if m.Init == nil {
		return errors.New("fuzztape: Machine.Init is nil")
	}
	if len(m.Ops) == 0 {
		return errors.New("fuzztape: Machine has no Ops")
	}
	for i, op := range m.Ops {
		if op.Weight < 0 {
			if op.Name != "" {
				return fmt.Errorf("fuzztape: Op %q has negative Weight %d", op.Name, op.Weight)
			}
			return fmt.Errorf("fuzztape: Op[%d] has negative Weight %d", i, op.Weight)
		}
		if op.Apply == nil {
			if op.Name != "" {
				return fmt.Errorf("fuzztape: Op %q has nil Apply", op.Name)
			}
			return fmt.Errorf("fuzztape: Op[%d] has nil Apply", i)
		}
	}
	return nil
}

// Fuzz registers the machine as the fuzz function of f. Corpus files,
// -fuzztime budgets, minimization, and seeds via f.Add behave as for
// any other fuzz target.
//
// go test keeps a fuzz target's corpus under testdata/fuzz/ and the
// target's own name, whatever [Machine.Name] says. If Name is set to
// something else, the target and [Machine.Run] use different corpora,
// and Fuzz logs that.
//
// When an input fails, Fuzz logs a replay token for it, as Run does
// for the inputs it shrinks: the logged go test command, with
// -fuzztape.replay, runs that one input in this target again and
// checks that it still selects the same ops. Under go test -fuzz the
// token carries the input go test minimized and saved in testdata/fuzz.
// With -fuzztape.replay set, Fuzz runs that one input and skips the
// rest of the seed corpus.
//
// Stall does not apply here. The fuzzing engine runs inputs in worker
// processes and already supervises them: a worker that stops responding
// is killed and its input recorded as a crasher. A watchdog in this
// process would be watching the coordinator, which runs no inputs of
// its own and would look stalled the moment it started orchestrating.
func (m Machine[S]) Fuzz(f *testing.F) {
	if err := m.validate(); err != nil {
		f.Helper()
		f.Fatal(err)
	}
	if m.Name != "" && m.Name != f.Name() {
		f.Logf("fuzztape: Machine.Name %q is not the fuzz target's name %q: Run saves to testdata/fuzz/%s, but this target reads testdata/fuzz/%s",
			m.Name, f.Name(), m.Name, f.Name())
	}
	if tok := string(*replayFlag); tok != "" {
		m.fuzzReplay(f, tok)
		return
	}
	var targets fuzzTargets
	f.Fuzz(func(t *testing.T, data []byte) {
		var r Result
		// Deferred, because Fatalf ends the input with a Goexit.
		defer func() {
			if t.Failed() {
				t.Logf("fuzztape: replay: %s", rerunReplay(f.Name(), 0, data, newReplayTrace(m.Ops, r.Records)))
			}
		}()
		m.runTape(t, data, true, nil, &r, nil, nil, nil)
		if line := targets.observe(r.targets); line != "" {
			t.Logf("%s", line)
		}
	})
}

// fuzzReplay replays tok as the one input of the fuzz target f. Under
// go test without -fuzz, f.Fuzz also runs the target's seed corpus;
// every input other than the token's is skipped.
func (m Machine[S]) fuzzReplay(f *testing.F, tok string) {
	rt, err := parseReplayToken(tok)
	if err != nil {
		f.Fatal(err)
	}
	if err := rt.checkTest(f.Name()); err != nil {
		f.Fatal(err)
	}
	if fl := flag.Lookup("test.fuzz"); fl != nil && fl.Value.String() != "" {
		f.Fatal("fuzztape: -fuzztape.replay runs one input and cannot be combined with -fuzz")
	}
	f.Add(rt.data)
	ran := false
	f.Fuzz(func(t *testing.T, data []byte) {
		if ran || !bytes.Equal(data, rt.data) {
			t.Skip("fuzztape: -fuzztape.replay runs only the token's input, once")
		}
		ran = true
		m.replay(t, rt, nil)
	})
}

// Run checks the machine inside an ordinary test: first every seed
// input saved under testdata/fuzz for Name, then iters pseudo-random
// inputs; iters <= 0 means 100. Once an input reports a score with
// [T.Target], later inputs are guided toward higher scores, and some
// are mutants of a random input that passed, with the arguments of one
// op or one drawn value copied over another of the same name or kind,
// which reaches failures that need two ops to agree on a value. On
// failure Run shrinks the failing input, logs the minimal op sequence,
// and saves the input under testdata/fuzz/ for permanent replay, in
// the directory [Machine.Name] describes.
//
// Run stops at its first failure. With -fuzztape.failures=all it
// instead tries the rest of its inputs, outside the test, for failures
// of other kinds: reported from another place, with another format
// string, or in another phase. It reports, shrinks, and saves each such
// failure as it did the first, and counts failures of a kind already
// found without reporting them again. The search stops halfway to the
// test's deadline, leaving time to shrink what it found. A Bubble
// machine stops at its first failure even so, because its inputs can
// run only under the test, where a failure cannot be taken back, and
// so does every machine under go test -failfast, which runs no subtest
// after one has failed. Run stops at its first failure by default, as
// Hegel does.
//
// Run executes a passing random case without a subtest, so it costs no
// subtest and prints nothing under go test -v. It reports a failing
// case in a subtest named caseNNNN, running the input once more there
// so the report carries the file:line, Errorf and Logf lines, and panic
// stack of a run under the test. -fuzztape.subtests, or a -test.run
// pattern containing a '/', runs every case in its own subtest
// instead, which -test.run 'TestX/case0003' needs to select one case.
// Under the default, an op that calls FailNow, SkipNow or Goexit on the
// test's own *testing.T ends the whole test, and Run fails it.
//
// Under go test -artifacts, Run also writes each failing input it
// saves, and its draws report, to the test's artifact directory
// ([testing.T.ArtifactDir]) as <hash>.tape.bin and <hash>.draws.txt.
//
// Once every random case has passed, Run logs a census of them and
// makes the health checks [Machine.Health] configures, failing t if the
// run tested too little; see [Health].
//
// The random inputs come from a fresh seed on every run, which Run logs
// with the go test command that reruns it. A machine that calls
// [T.Target] gets mutants made from what earlier cases decoded to, so
// for it a seed names the same cases only if it decodes an input the
// same way every time, and only when every case runs: a -test.run
// pattern selecting one case changes the mutants after the cases it
// skips.
//
// The package documentation describes the -fuzztape flags, -short
// scaling and coverage guidance.
//
// Replaying the corpus here is what keeps the two modes symmetric: a
// failure found by Run is saved as a seed, and that seed is then
// checked by go test with no -fuzz flag, not only by the fuzz target.
//
// Both paths are relative to the process working directory, which go
// test sets to the directory of the package under test, so they land
// in that package's testdata/fuzz/<Name>. A test that changes the
// working directory, or a Run reached from another package, reads and
// writes somewhere else.
func (m Machine[S]) Run(t *testing.T, iters int) {
	if err := m.validate(); err != nil {
		t.Helper()
		t.Fatal(err)
	}
	if m.Name == "" {
		m.Name = defaultName(t)
	}
	if settingErr != nil {
		t.Fatal(settingErr)
	}
	w := m.startWatchdog()
	defer w.stop()
	if tok := string(*replayFlag); tok != "" {
		m.runReplayToken(t, tok, w)
		return
	}
	if !m.replaySeeds(t, w) {
		return
	}
	if iters <= 0 {
		iters = 100
	}
	if testing.Short() && iters > 50 {
		if n := max(iters/5, m.Health.MinCases, minCasesDefault); n < iters {
			t.Logf("fuzztape: -short: scaling %d cases to %d", iters, n)
			iters = n
		}
	}
	seed := seedFlag.seed(t.Name())
	g, why := newGuide(seed, func(d []byte) { m.execT(t, d, w, nil, nil) })
	if why != "" {
		t.Log(why)
	}
	propose := steering.Get(m.steeringConfig)
	if g == nil && propose != nil {
		g = newFeatureGuide(seed)
	}
	if g != nil {
		defer g.release()
		g.limit(iters)
		t.Logf("fuzztape: seed %d, guided (%s) (rerun: %s)", seed, g, g.rerun(t.Name(), seed))
	} else {
		t.Logf("fuzztape: seed %d (rerun: %s)", seed, rerun(t.Name(), seed))
	}
	s := newSearch(seed, iters)
	s.guide = g
	if m.MaxOps > 0 {
		s.maxOps = m.MaxOps
	}
	h := newHealth(m.Ops)
	var fs failures
	var scratch choiceLog
	var feats featureLog
	scratch.feats = &feats
	subtests := bool(*subtestsFlag) || hasSubtestPattern()
	hunt(s, iters, func(i int, d []byte) (map[string]float64, *choiceLog, bool, bool) {
		name := fmt.Sprintf("case%04d", i)
		sw := swarmFor(s, m.Ops)
		bi := biasFor(s)
		ru := reuseFor(s)
		var r Result
		if len(fs.found) > 0 {
			r, log, idx, novel := m.again(t, name, d, w, &fs, sw, bi, ru)
			if novel {
				t.Logf("fuzztape: %s fails differently from the %d failure(s) before it", name, len(fs.found)-1)
				shrunkOps, replayCmd := m.reportFailureWith(t, uint64(seed), d, r.Failure, len(r.Records), w)
				fs.recordReport(idx, shrunkOps, replayCmd)
			}
			if r.Failure == nil && !r.hasApplied() {
				log = nil
			}
			return r.targets, log, r.Failure == nil, fs.more()
		}
		scratch.reset(sw, bi, ru)
		feats.reset()
		log := &scratch
		var ok bool
		if g != nil {
			g.begin()
		}
		// An input the guide derived from an earlier one inherits its
		// op selections, so it says nothing about how the machine's ops
		// are selected: the health census counts only the search's own.
		ch := h
		if s.guided {
			ch = nil
		}
		if subtests {
			ran := false
			ok = t.Run(name, func(t *testing.T) {
				ran = true
				m.runTapeLog(t, d, true, false, nil, &r, w, ch, log)
			})
			// A case -test.run filtered out never ran: it is not a case
			// that applied no op, and counting it as one fails the health
			// of a run that replays only its seeds.
			switch {
			case !ran:
				h.filtered++
			case ch != nil:
				h.endCase()
			}
		} else {
			r = m.execDirect(t, name, d, w, ch, log)
			ok = r.Failure == nil
		}
		if g == nil && feats.any() {
			// The first input to report a T.Feature starts guidance.
			g = newFeatureGuide(seed)
			g.limit(iters)
			s.guide = g
			t.Logf("fuzztape: %s reported a feature; guided by features from here", name)
		}
		if g != nil {
			g.end(d, log, ok)
			if ok && propose != nil {
				g.propose(d, propose(d, draws(log), g.fresh), g.fresh)
			}
		}
		if ok {
			if !r.hasApplied() {
				log = nil
			}
			return r.targets, log, true, !h.stop(m.Health, iters)
		}
		idx, _ := fs.add(t, r.Failure)
		shrunkOps, replayCmd := m.reportFailureWith(t, uint64(seed), d, r.Failure, len(r.Records), w)
		fs.recordReport(idx, shrunkOps, replayCmd)
		return nil, log, false, failuresFlag.all && !m.Bubble && !failFast() && fs.more()
	})
	if len(s.labels) > 0 {
		t.Logf("fuzztape: target max %s", s)
	}
	if g != nil {
		t.Log(g.census())
	}
	if len(fs.found) > 0 {
		if len(fs.found) > 1 || fs.dups > 0 || (failuresFlag.all && !m.Bubble && !failFast()) {
			t.Log(fs.summary())
		}
		return
	}
	h.report(t, m.Health)
}

// execDirect runs a random case of Run on t's goroutine rather than in
// a subtest, which costs a passing case no subtest and no output. A
// failing case is then run once more in a subtest named for it, the
// way every case runs under -fuzztape.subtests, so that its report
// carries what only a run under the test can: the file:line of each
// Errorf and Fatalf, every one of them, the case's Logf lines, and a
// panic's stack. If that run passes, the subtest reports what the
// first one found.
//
// An op that calls FailNow, SkipNow or runtime.Goexit on t itself, not
// on its *T, now ends Run's goroutine, where under a subtest it ended
// only the subtest. execDirect marks t failed when that happens, so a
// t.Skip meant for the whole test cannot pass the Run silently.
func (m Machine[S]) execDirect(t *testing.T, name string, data []byte, w *watchdog, h *health, log *choiceLog) Result {
	returned := false
	defer func() {
		if !returned {
			t.Errorf("fuzztape: %s ended the test from inside the machine: an op, Init or Check called FailNow, SkipNow or runtime.Goexit on the *testing.T, which ends the whole test; use the *fuzztape.T it was given", name)
		}
	}()
	r := m.execTHealth(t, data, w, nil, h, log)
	if h != nil {
		h.endCase()
	}
	returned = true
	if r.Failure == nil {
		return r
	}
	var again Result
	t.Run(name, func(t *testing.T) {
		m.runTapeLog(t, data, true, false, nil, &again, w, nil, nil)
		if again.Failure == nil {
			t.Errorf("%s", r.Failure.Message)
			t.Logf("fuzztape: passed when run again under the test; op sequence when it failed (%d ops):\n\t%s",
				len(r.Records), strings.Join(formatRecords(r.Records), "\n\t"))
		}
	})
	if again.Failure != nil {
		return again
	}
	return r
}

// hasSubtestPattern reports whether -test.run selects subtests, as
// "TestX/case0003" does. Run then runs every case in a subtest, so the
// pattern can match it.
func hasSubtestPattern() bool {
	f := flag.Lookup("test.run")
	return f != nil && strings.Contains(f.Value.String(), "/")
}

// defaultRuns counts, per test, the Runs that left Machine.Name empty.
var defaultRuns struct {
	sync.Mutex
	n map[*testing.T]int
}

// defaultName returns the corpus name for a Run on t with no
// Machine.Name: t.Name() escaped by escapeName, and "#n" for the nth
// such Run on t after the first.
func defaultName(t *testing.T) string {
	defaultRuns.Lock()
	if defaultRuns.n == nil {
		defaultRuns.n = make(map[*testing.T]int)
	}
	defaultRuns.n[t]++
	n := defaultRuns.n[t]
	defaultRuns.Unlock()
	name := escapeName(t.Name())
	if n == 1 {
		t.Cleanup(func() {
			defaultRuns.Lock()
			delete(defaultRuns.n, t)
			defaultRuns.Unlock()
		})
		return name
	}
	return name + "#" + strconv.Itoa(n)
}

// escapeName makes a test name one directory name: it writes '/', '%',
// '#', control bytes and the characters Windows rejects in file names
// as %XX. Because '%' is escaped too, distinct names stay distinct, and
// because '#' is, a "#n" suffix cannot be confused with a name.
func escapeName(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f || strings.IndexByte(`/\%#:*?"<>|`, c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// reportFailureWith shrinks data, saves it as a seed, and logs the shrunk op
// sequence (with post-op state snapshots) and replay token before the raw
// bytes and draws report. It returns the shrunk op count (-1 if the draws
// report did not run) and the replay command.
func (m Machine[S]) reportFailureWith(t *testing.T, seed uint64, data []byte, found *Failure, origOps int, w *watchdog) (int, string) {
	out, cost := m.shrink(t, data, found, w)
	shrunk := !bytes.Equal(out, data)
	data = out
	// The seed is saved before draws executes the input once more, so a
	// test killed at its deadline during that execution has it.
	path, saveErr := writeCorpusFile(m.Name, data)
	var report string
	var r Result
	hasReport := false
	if td, ok := t.Deadline(); !fits(time.Now(), td, ok, cost) {
		t.Logf("fuzztape: no time left before the test's deadline to report the op sequence and draws; run the replay command below to see them")
	} else {
		report, r = m.draws(t, data)
		hasReport = true
	}
	shrunkOps := -1
	if hasReport {
		shrunkOps = len(r.Records)
		if origOps > shrunkOps {
			t.Logf("fuzztape: shrunk %d ops -> %d ops", origOps, shrunkOps)
		}
		t.Logf("fuzztape: op sequence (%d ops):\n\t%s", shrunkOps, strings.Join(formatRecordsWithStates(r.Records), "\n\t"))
	}
	tok := encodeReplayTokenFor(userTestPath(t.Name()), seed, data, nil)
	if hasReport {
		tok = encodeTokenFromRecords(t.Name(), seed, data, m.Ops, r.Records)
	}
	replayCmd := replayCommand(t.Name(), tok)
	if reportEnabled() {
		rf := r.Failure
		if !hasReport || rf == nil {
			rf = found
		}
		rec := newFailureRecord(t, "search", rf, r.Records, tok, replayCmd)
		if saveErr == nil {
			rec.Corpus = filepath.ToSlash(path)
		}
		if origOps > shrunkOps && shrunkOps >= 0 {
			rec.ShrunkFrom = origOps
		}
		writeReport(t, rec)
	}
	t.Logf("fuzztape: replay: %s", replayCmd)
	if !shrunk {
		t.Logf("fuzztape: failing input, not shrunk, %d bytes: %x", len(data), data)
	} else {
		t.Logf("fuzztape: shrunk failing input to %d bytes: %x", len(data), data)
	}
	if saveErr != nil {
		t.Logf("fuzztape: save corpus file: %v", saveErr)
	} else {
		t.Logf("fuzztape: saved failing input to %s", path)
	}
	if hasReport {
		t.Log(report)
	}
	if artifactsEnabled() {
		writeArtifacts(t, data, report)
	}
	if m.OnFailure != nil {
		m.OnFailure(t, data, r)
	}
	return shrunkOps, replayCmd
}

// writeArtifacts writes a failing input, and its draws report if there
// is one, to t's artifact directory. The files are named for the
// input's SHA-256, so the failures of one test do not overwrite each
// other.
func writeArtifacts(t *testing.T, data []byte, report string) {
	sum := sha256.Sum256(data)
	base := filepath.Join(t.ArtifactDir(), fmt.Sprintf("%x", sum[:8]))
	write := func(path string, b []byte) {
		if err := os.WriteFile(path, b, 0o666); err != nil {
			t.Logf("fuzztape: write artifact: %v", err)
			return
		}
		t.Logf("fuzztape: wrote artifact %s", path)
	}
	write(base+".tape.bin", data)
	if report != "" {
		write(base+".draws.txt", []byte(report+"\n"))
	}
}

// artifactsEnabled reports whether the test binary is running with
// -test.artifacts. Without it, t.ArtifactDir is a temporary directory
// removed when the test ends, so writing there would only waste time.
func artifactsEnabled() bool {
	f := flag.Lookup("test.artifacts")
	return f != nil && f.Value.String() == "true"
}

// draws executes data once more with a choice log attached and renders
// what each op drew and what the sequence logged. The execution reports nothing to t: the failure it
// reproduces has already been reported, by the case that found it.
func (m Machine[S]) draws(t *testing.T, data []byte) (string, Result) {
	log := &choiceLog{sites: []site{}, notes: new([]string), states: true}
	r := m.execT(t, data, nil, nil, log)
	return drawReport(data, log, r), r
}

// execT executes data as exec1 does, reporting nothing to t, and under
// Bubble inside a synctest bubble on t. A goroutine the input leaves
// blocked panics out of synctest.Test; execT records that as the
// failure runTape reports for it.
//
// It runs no subtest. Shrinking and the draws report execute an input
// many times for a test that has already failed, and under -failfast
// t.Run returns without running anything once a test has failed, which
// would make every execution pass.
func (m Machine[S]) execT(t *testing.T, data []byte, w *watchdog, splits *[]int, log *choiceLog) Result {
	return m.execTHealth(t, data, w, splits, nil, log)
}

// execTHealth is execT that also counts the input in h, if h is
// non-nil. Run uses it for random cases that it runs without a subtest.
func (m Machine[S]) execTHealth(t *testing.T, data []byte, w *watchdog, splits *[]int, h *health, log *choiceLog) (r Result) {
	defer w.tick()
	if m.OnExec != nil {
		// Run after the exit check so the hook sees a blocked goroutine.
		defer func() { m.OnExec(data, r) }()
	}
	if !m.Bubble {
		return m.execute(data, splits, h, log, t.Name())
	}
	defer catchBubbleFailure(&r)
	synctest.Test(t, func(*testing.T) { r = m.execute(data, splits, h, log, t.Name()) })
	return r
}

// catchBubbleFailure records a panic from the bubble's exit check
// unless the input already failed.
func catchBubbleFailure(r *Result) {
	if p := recover(); p != nil && r.Failure == nil {
		r.Failure = &Failure{
			Phase:   PhaseCleanup,
			Op:      len(r.Records) - 1,
			Message: fmt.Sprintf("fuzztape: %v", p),
			format:  "fuzztape: bubble deadlock",
			site:    "synctest.Test",
		}
	}
}

// replaySeeds runs every seed input saved for the machine's Name and
// reports whether all of them passed. It is a no-op when the corpus
// directory does not exist.
func (m Machine[S]) replaySeeds(t *testing.T, w *watchdog) bool {
	dir := filepath.Join("testdata", "fuzz", m.Name)
	entries, err := corpusEntries(dir)
	if err != nil {
		t.Errorf("fuzztape: %v", err)
		return false
	}
	ok := true
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := readCorpusFile(path)
		if err != nil {
			t.Errorf("fuzztape: %v", err)
			ok = false
			continue
		}
		var r Result
		if !t.Run("seed/"+e.Name(), func(t *testing.T) {
			m.runTape(t, data, true, nil, &r, w, nil, &choiceLog{states: true})
		}) {
			t.Logf("fuzztape: seed %s still fails; it is already minimal, so it is not reshrunk", path)
			tok := encodeTokenFromRecords(t.Name(), 0, data, m.Ops, r.Records)
			replayCmd := replayCommand(t.Name(), tok)
			t.Logf("fuzztape: replay: %s", replayCmd)
			if reportEnabled() && r.Failure != nil {
				rec := newFailureRecord(t, "seed", r.Failure, r.Records, tok, replayCmd)
				rec.Corpus = filepath.ToSlash(path)
				writeReport(t, rec)
			}
			ok = false
		}
	}
	return ok
}

// corpusEntries lists the seed files in dir. A missing directory is an
// empty corpus, which is not an error: a machine need not have one. Every
// other failure is reported, because it means the seeds that should have
// replayed did not — a regular file where the directory belongs, say, which
// go test itself refuses with "not a directory". Silently reporting success
// there loses the regression the corpus exists to keep.
func corpusEntries(dir string) ([]os.DirEntry, error) {
	return fuzzfile.ReadDir(dir)
}

// runTape runs one input, inside a synctest bubble if Bubble is set,
// and logs the op sequence if the input fails. The bubble goes here
// rather than around Run or Fuzz because both run each case as a
// subtest, and t.Run panics inside a bubble.
//
// A bubble reports a goroutine the sequence left blocked by panicking
// out of synctest.Test, after the sequence itself has returned. Turning
// that back into an ordinary failure is what keeps the rest of the
// package working on it: without the recover the test binary dies on
// the spot, with no shrinking, no op sequence, and no corpus file. A
// panic from an op never gets this far — runOps converts those, for
// bubbled and unbubbled machines alike, so that whether a panic shrinks
// does not depend on Bubble.
// Recovering is safe because the blocked goroutines stay in their
// abandoned bubble, where they can no longer affect later inputs. The
// stacks are worth printing only for the input Run failed on, not for
// the shrink attempts that follow, which by then are reporting the
// leaks of every attempt before them.
func (m Machine[S]) runTape(t *testing.T, data []byte, stacks bool, splits *[]int, out *Result, w *watchdog, h *health, log *choiceLog) {
	m.runTapeLog(t, data, stacks, true, splits, out, w, h, log)
}

func (m Machine[S]) runTapeLog(t *testing.T, data []byte, stacks, logOps bool, splits *[]int, out *Result, w *watchdog, h *health, log *choiceLog) {
	// Registered first, so it runs last: the input has completed, for
	// the watchdog's purposes, once everything else here has run.
	defer w.tick()
	if out == nil && (m.OnExec != nil || log != nil && log.states) {
		out = new(Result)
	}
	if m.OnExec != nil {
		defer func() { m.OnExec(data, *out) }()
	}
	var applied []string
	defer func() {
		if m.Bubble {
			if r := recover(); r != nil {
				if out != nil && out.Failure == nil {
					out.Failure = &Failure{
						Phase:   PhaseCleanup,
						Op:      len(applied) - 1,
						Message: fmt.Sprintf("fuzztape: %v", r),
						format:  "fuzztape: bubble deadlock",
						site:    "synctest.Test",
					}
				}
				if stacks {
					t.Errorf("fuzztape: %v\n\n%s", r, bubbleStacks())
				} else {
					t.Errorf("fuzztape: %v", r)
				}
			}
		}
		if t.Failed() && logOps {
			lines := applied
			if log != nil && log.states {
				lines = formatRecordsWithStates(out.Records)
				if len(applied) > len(out.Records) {
					// A panic outside an op adds a note no record carries.
					lines = append(lines, applied[len(out.Records):]...)
				}
			}
			t.Logf("fuzztape: op sequence (%d ops):\n\t%s", len(applied), strings.Join(lines, "\n\t"))
		}
	}()
	if !m.Bubble {
		m.runOps(t, data, &applied, splits, out, h, log)
		return
	}
	synctest.Test(t, func(t *testing.T) { m.runOps(t, data, &applied, splits, out, h, log) })
}

// Replay runs one input against a fresh system, as a subtest of t, and
// reports whether it passed. It is what a saved corpus file needs to be
// re-run by hand, and what a generated reproduction case calls.
func (m Machine[S]) Replay(t *testing.T, data []byte) bool {
	return t.Run("replay", func(t *testing.T) { m.runTape(t, data, true, nil, nil, nil, nil, nil) })
}

// Trace replays data against a fresh system and returns the names of
// the ops it applied, in order, with rejected ops marked. It is the
// decoded meaning of an input: the same thing a failing case logs,
// available without failing.
//
// The replay applies the sequence for real, as [Machine.Exec] does,
// and reports on a subtest of t if the input fails the machine. An op
// that panics is reported and marked in the trace, not swallowed: an
// input that crashes the machine is the most broken thing a corpus can
// hold, and a trace that hid it would report it as decoding to nothing.
//
// Deprecated: Use [Machine.Exec] and the Name, Outcome and Reason of
// its Records. For a Bubble machine, use [Machine.ExecTest].
// Trace will be removed in v0.7.0.
func (m Machine[S]) Trace(t *testing.T, data []byte) []string {
	var applied []string
	t.Run("trace", func(t *testing.T) {
		// Under Bubble a goroutine the sequence left blocked panics out
		// of synctest.Test after runOps has returned; recovering it here
		// is what runTape does for the same reason. Op panics do not
		// reach this: runOps reports them itself.
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("fuzztape: %v", r)
			}
		}()
		m.runOpsMaybeBubbled(t, data, &applied)
	})
	return applied
}

// runOpsMaybeBubbled runs one input for its op names alone, without the
// failure reporting runTape adds.
func (m Machine[S]) runOpsMaybeBubbled(t *testing.T, data []byte, applied *[]string) {
	if !m.Bubble {
		m.runOps(t, data, applied, nil, nil, nil, nil)
		return
	}
	synctest.Test(t, func(t *testing.T) { m.runOps(t, data, applied, nil, nil, nil, nil) })
}

// Splits reports the tape offsets at which the ops decoded from data
// begin, by replaying data against a fresh system in a subtest of t, so
// that data[splits[i]:splits[i+1]] holds the bytes of op i. Cutting or
// splicing inputs at these offsets edits whole operations.
//
// The replay applies the sequence for real: Init runs, ops run, and if
// the input fails the machine the failure is reported on the subtest.
// Under Bubble each replay that fails its exit check leaves another
// set of blocked goroutines behind in an abandoned bubble — bounded
// and harmless, as for shrink attempts, but visible in goroutine
// dumps.
//
// A terminal offset, just past the last byte the sequence consumed, is
// appended only when the sequence ended on its own terms. If the input
// ran out inside the last operation, that operation decoded part of
// itself from zeros past the end and there is no trailing offset:
// appending bytes there would be read by that operation rather than
// starting a new one, so it is not a boundary a caller can graft onto.
//
// Deprecated: Use [Result.Splits] from [Machine.Exec], which holds the
// same offsets. For a Bubble machine, use [Machine.ExecTest].
// Splits will be removed in v0.7.0.
func (m Machine[S]) Splits(t *testing.T, data []byte) []int {
	m.OnExec = nil
	var splits []int
	t.Run("splits", func(t *testing.T) { m.runTape(t, data, false, &splits, nil, nil, nil, nil) })
	return splits
}

// bubbleStacks returns the stacks of the goroutines running in a
// synctest bubble, which for a bubble that just failed its exit check
// are the goroutines it left blocked.
func bubbleStacks() string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var keep []string
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(g, "synctest bubble") {
			keep = append(keep, g)
		}
	}
	return strings.Join(keep, "\n\n")
}

// runOps runs one input under a test. It appends the name of each op it
// applies to *applied, which outlives it so that the caller can report the
// sequence even when the failure surfaces after runOps has returned. If
// splits is non-nil it records each op's starting tape offset, plus one final
// offset past the last byte consumed.
//
// The execution itself is exec, shared with [Machine.Exec]; runOps only
// supplies the test to report through and renders the history it accumulates.
func (m Machine[S]) runOps(tb *testing.T, data []byte, applied *[]string, splits *[]int, out *Result, h *health, log *choiceLog) {
	var result Result
	e := &execution[S]{
		reporter: testReporter{tb: tb},
		result:   &result,
		stacks:   true,
		phase:    PhaseInit,
		op:       -1,
		health:   h,
	}
	// Registered before exec runs, so the history and the result are
	// both delivered even when Fatalf ends the sequence with a Goexit.
	defer func() {
		*applied = e.applied()
		if out != nil {
			*out = result
		}
	}()
	tape := New(data)
	tape.log = log
	m.exec(&T{Tape: tape, report: e}, e, splits)
}

// shrink reduces a failing input while it keeps failing the same way.
// It edits the choices the input decodes to (see choiceShrinker), and
// then runs the byte passes of shrinkBytes as a fallback, keeping an
// edit only if it is smaller in the choice order. Setting
// -fuzztape.shrink=bytes runs the byte passes alone. Every execution
// goes through execT, so under Bubble it runs in a bubble on t.
//
// "The same way" is the part that makes the result trustworthy. A
// smaller input that fails for an unrelated reason is not a smaller
// case of the original bug, and reporting it as one sends the reader
// after the wrong defect while the original goes unfixed. Shrinking
// touches every byte, so it is well placed to wander into a second bug.
// Attempts are therefore accepted only when they reproduce the original
// failure's identity (see Failure.sameAs), which is more than Go's own
// minimizer requires of a crasher.
//
// The identity is found, the failure of the case that found data. The
// case is evidence of nothing, having been selected for failing, so
// shrink replays data up to confirmReplays times, stopping once it has
// both failed as found and passed. If no replay fails as found, the
// failure is nondeterministic or appears only under Run, and shrinking
// would chase whatever failure the next attempt happens to hit, possibly
// another bug's; shrink logs that and returns data unshrunk. A nil found
// takes the identity from the first replay that fails.
//
// The result is replayed too, and must fail as reliably as data did: on
// every one of n replays if data did, and on one of confirmReplays if
// data also passed. n is at least confirmReplays and grows with the time
// the search took, up to maxConfirmReplays, so that the extra replays
// cost at most an eighth of it. A candidate that fails with probability
// p passes the first rule with probability p^n (6% for p = 0.5 and n =
// 4, 0.002% for n = 16) and the second with 1-(1-p)^4 (94% for p =
// 0.5), so a failure that reproduces every time is not traded for a
// smaller one that reproduces sometimes. A machine that fails
// deterministically pays those replays at each end, and nothing per
// attempt.
//
// The smallest inputs of a real system often fail only sometimes when
// larger ones fail every time: a fault that needs a race to land. So
// when the result fails the rule, shrink tries up to fallbackCandidates
// of the smaller inputs the search kept before it, newest first and then
// at exponentially growing distances back, by the same rule, and returns
// the first that passes, or data if none does.
//
// Shrinking stops at a deadline (see shrinkDeadline) and reports the
// smallest failing input found by then. A replay that might not finish,
// with the draws report after it, before t's deadline is not started, and
// shrink returns data, so a slow machine is reported rather than killed
// by go test's -timeout. Replays of the shrunk input are timed by its own
// executions, which are usually much faster than data's. shrink also
// returns how long the input it returns takes to execute, for the
// caller's own executions of it.
func (m Machine[S]) shrink(t *testing.T, data []byte, found *Failure, w *watchdog) (out []byte, cost time.Duration) {
	td, hasTD := t.Deadline()
	// replay runs d once, outside the shrink budget, and returns its
	// failure. *cost is the longest an execution of d has taken. replay
	// reports false without running d if one more execution and the
	// draws report might not finish before t's deadline.
	replay := func(d []byte, cost *time.Duration) (*Failure, bool) {
		if !fits(time.Now(), td, hasTD, 2**cost) {
			return nil, false
		}
		start := time.Now()
		f := m.execT(t, d, w, nil, nil).Failure
		*cost = max(*cost, time.Since(start))
		return f, true
	}
	var dataCost time.Duration
	// Replay data until it has both failed as found and passed, which
	// shows it flaky, or confirmReplays times.
	want, hits, runs := found, 0, 0
	for runs < confirmReplays && (hits == 0 || hits == runs) {
		f, ok := replay(data, &dataCost)
		if !ok {
			t.Logf("fuzztape: no time left before the test's deadline to replay the failure; not shrinking")
			return data, dataCost
		}
		runs++
		if want == nil {
			want = f
		}
		if f != nil && want.sameAs(f) {
			hits++
		}
	}
	if hits == 0 {
		t.Logf("fuzztape: the failure did not reproduce in %d replays (nondeterministic, or it fails only under Run); not shrinking", confirmReplays)
		return data, dataCost
	}
	cost = dataCost
	var kept []keptInput
	start := time.Now()
	out = m.reduce(t, data, w, want, &cost, &kept)
	if bytes.Equal(out, data) {
		return data, dataCost
	}
	// The result must fail as reliably as data did: on every replay if
	// data did, and on one of confirmReplays if data was seen to pass.
	// A failure that fails every time is not traded for one that fails
	// sometimes. Replaying stops as soon as the outcome is decided.
	need, most := 1, confirmReplays
	if hits == runs {
		need = confirmCount(time.Since(start), cost)
		most = need
	}
	// confirm replays d until it has failed as found need times or can
	// no longer, and reports how often it did. timeout reports that a
	// replay was not started for lack of time, before d had failed
	// confirmReplays times in a row; past that, the deadline cuts the
	// extra replays short and d counts as confirmed.
	confirm := func(d []byte, cost *time.Duration) (dHits, dRuns int, timeout bool) {
		for dHits < need && dRuns-dHits <= most-need && dRuns < most {
			f, ok := replay(d, cost)
			if !ok {
				if dHits == dRuns && dHits >= confirmReplays {
					return need, dRuns, false
				}
				return dHits, dRuns, true
			}
			dRuns++
			if want.sameAs(f) {
				dHits++
			}
		}
		return dHits, dRuns, false
	}
	outHits, outRuns, timeout := confirm(out, &cost)
	if timeout {
		t.Logf("fuzztape: no time left before the test's deadline to confirm the shrunk input %x; reporting the input unshrunk", out)
		return data, dataCost
	}
	if outHits >= need {
		return out, cost
	}
	t.Logf("fuzztape: the shrunk input %x failed as found in only %d of %d replays, where the input failed in %d of %d (nondeterministic, or it fails only under Run)", out, outHits, outRuns, hits, runs)
	// A larger input reduce kept on the way may fail as reliably as data
	// does when its result does not. The newest few are tried, newest
	// first, by the same rule.
	tried := 0
	for i, step := len(kept)-1, 1; i >= 0 && tried < fallbackCandidates; i -= step {
		if tried >= 3 {
			step *= 2
		}
		c := kept[i]
		if bytes.Equal(c.data, out) {
			continue
		}
		tried++
		h, r, timeout := confirm(c.data, &c.cost)
		if timeout {
			t.Logf("fuzztape: no time left before the test's deadline to confirm a larger shrunk input; reporting the input unshrunk")
			return data, dataCost
		}
		if h >= need {
			t.Logf("fuzztape: kept the smaller input %x instead, which failed as found in %d of %d replays", c.data, h, r)
			return c.data, c.cost
		}
	}
	t.Logf("fuzztape: no smaller input among the last %d kept failed as reliably; reporting the input unshrunk", tried)
	return data, dataCost
}

// fallbackCandidates is how many of the inputs reduce kept before its
// result shrink tries when the result does not fail reliably enough:
// the newest three, then inputs 2, 4, 8, ... further back, since a
// search that drifted into flaky inputs usually kept many in a row.
const fallbackCandidates = 8

// A keptInput is an input reduce saw fail as wanted, and how long its
// execution took.
type keptInput struct {
	data []byte
	cost time.Duration
}

// fits reports whether work taking need, started at now, ends before
// deadline, or whether there is no deadline (has is false).
func fits(now, deadline time.Time, has bool, need time.Duration) bool {
	return !has || now.Add(need).Before(deadline)
}

// confirmReplays is how many times shrink replays an input to see it
// fail, before and after shrinking it. Hegel makes as many replays of a
// failure before shrinking it (FIRST_CHECK_REPLAYS in libhegel's
// test_runner.rs).
const confirmReplays = 4

// maxConfirmReplays bounds the replays shrink makes of its result when
// the input failed on every replay (see confirmCount).
const maxConfirmReplays = 16

// confirmCount returns how many times in a row shrink requires its
// result to fail, when the input failed every time: confirmReplays, and
// as many more, up to maxConfirmReplays, as fit in an eighth of the time
// the search took or in confirmSlack, whichever is longer, at cost each.
// A machine that runs in microseconds pays 16 replays, which let a
// result that fails half the time through once in 65536 shrinks rather
// than once in 16.
var confirmCount = func(search, cost time.Duration) int {
	if cost <= 0 {
		return maxConfirmReplays
	}
	extra := max(search/8, confirmSlack) / cost
	return int(min(confirmReplays+extra, maxConfirmReplays))
}

// confirmSlack is the time shrink may spend on extra replays of its
// result however short the search was.
const confirmSlack = 100 * time.Millisecond

// reduce is shrink's search: it returns the smallest input it finds that
// fails as want, starting from data. *cost is how long data takes to
// execute, and reduce sets it to how long the last smaller input that
// kept the failure took, which is usually the one it returns. It appends
// each such input to *kept, in the order found. Once it has one, it stops
// in time to leave t's deadline room for shrink's replays of it and the
// draws report.
func (m Machine[S]) reduce(t *testing.T, data []byte, w *watchdog, want *Failure, cost *time.Duration, kept *[]keptInput) []byte {
	// attempt runs d, recording its op offsets in splits and its choices
	// in log for whichever is non-nil, and reports whether it keeps the
	// failure (see execT).
	runs := 0
	start := time.Now()
	td, hasTD := t.Deadline()
	deadline := shrinkDeadline(start, td, hasTD)
	lateAt := shrinkLate(start, deadline)
	stopped, shrunk, late := false, false, false
	defer func() {
		switch {
		case stopped:
			t.Logf("fuzztape: shrinking stopped at its deadline after %v and %d runs; the input may not be minimal", time.Since(start).Round(time.Millisecond), runs)
		case late:
			t.Logf("fuzztape: shrinking only deleted ops after %v, near its deadline, and ended after %d runs; the input may not be minimal", lateAt.Sub(start).Round(time.Millisecond), runs)
		}
	}()
	attempt := func(d []byte, splits *[]int, log *choiceLog) bool {
		// Once there is a smaller input to confirm, the search leaves
		// time for shrink's replays of it and the draws report.
		now := time.Now()
		if !now.Before(deadline) || shrunk && !fits(now, td, hasTD, (confirmReplays+3)**cost) {
			stopped = true
			return false
		}
		runs++
		f := m.execT(t, d, w, splits, log).Failure
		ok := want.sameAs(f)
		if ok && !bytes.Equal(d, data) {
			shrunk, *cost = true, time.Since(now)
			if n := len(*kept); len(d) <= len(data) && (n == 0 || !bytes.Equal((*kept)[n-1].data, d)) {
				*kept = append(*kept, keptInput{slices.Clone(d), *cost})
			}
		}
		return ok
	}
	isLate := func() bool {
		late = late || !time.Now().Before(lateAt)
		return late
	}
	return shrinkInput(data, attempt, func() bool { return stopped }, isLate)
}

// shrinkInput is the search Run's shrinking and [Machine.Shrink] share:
// it returns the smallest input it finds, starting from data, for which
// attempt reports true. attempt runs an input, recording its op offsets
// in splits and its choices in log for whichever is non-nil. stopped
// reports that attempt has stopped running inputs, at a deadline. late,
// if non-nil, reports that the deadline is near, where the search only
// deletes spans and skips the byte passes.
func shrinkInput(data []byte, attempt func(d []byte, splits *[]int, log *choiceLog) bool, stopped, late func() bool) []byte {
	attempts := 0
	splitsOf := func(d []byte) []int {
		var splits []int
		attempt(d, &splits, nil)
		return splits
	}
	// trim drops the bytes past the last one the sequence read. Byte
	// edits leave them behind: deleting an op's bytes can shorten the
	// sequence without shortening the input. They are not free to drop,
	// though, because an op may read Tape.Len, so the shorter input is
	// kept only if it still fails the same way.
	trim := func(d []byte) []byte {
		log := new(choiceLog)
		if !attempt(d, nil, log) {
			return d
		}
		if end := log.consumed(); end < len(d) && attempt(d[:end], nil, nil) {
			return d[:end]
		}
		return d
	}
	if !shrinkFlag.bytes {
		run := func(d []byte) (*choiceLog, bool) {
			log := new(choiceLog)
			return log, attempt(d, nil, log)
		}
		if s, ok := newChoiceShrinker(data, choiceBudget, run); ok {
			s.renew, s.limit, s.late = choiceBudget, choiceMaxAttempts, late
			s.shrink()
			if s.isLate() {
				return s.data
			}
			// The byte passes run last, as a fallback, under the same
			// rule: an edit is kept only if it is smaller in choice order.
			// Their budget is the sum of the phases' own.
			s.budget += 200 + 80 + 100 + 80
			return trim(shrinkBytes(s.data, &s.attempts, s.try, func(d []byte) []int {
				s.attempts++
				return splitsOf(d)
			}))
		}
	}
	// The byte passes repeat until a round changes nothing, so that
	// shrinking their result again returns it unchanged. Each round
	// that changes the input makes it shorter, or the same length with
	// a lower byte, so the rounds end; bytesRounds bounds them anyway.
	fails := func(d []byte) bool { attempts++; return attempt(d, nil, nil) }
	splits := func(d []byte) []int { attempts++; return splitsOf(d) }
	for range bytesRounds {
		out := trim(shrinkBytes(data, &attempts, fails, splits))
		if bytes.Equal(out, data) || stopped() {
			return out
		}
		data = out
	}
	return data
}

// bytesRounds bounds the rounds of byte passes the -fuzztape.shrink=bytes
// shrinker makes. Each round has the attempt budgets of shrinkBytes.
const bytesRounds = 20

// shrinkFor bounds the wall-clock time of one shrink. Attempt budgets
// bound the count, but a machine over real sockets or real time spends
// seconds per attempt, and a shrink that outlives go test's -timeout is
// killed before it reports the failure it was shrinking.
const shrinkFor = 5 * time.Minute

// shrinkLate returns when a shrink that started at start and must stop
// at deadline switches to deleting ops alone (see choiceShrinker.shrink):
// two thirds of the way there.
func shrinkLate(start, deadline time.Time) time.Time {
	return start.Add(deadline.Sub(start) * 2 / 3)
}

// shrinkDeadline returns when a shrink starting at now must stop: after
// shrinkFor, or at the halfway point to the test's deadline td if that is
// sooner, leaving the other half to report and save the result. has
// reports whether the test has a deadline.
func shrinkDeadline(now, td time.Time, has bool) time.Time {
	d := now.Add(shrinkFor)
	if half := now.Add(td.Sub(now) / 2); has && half.Before(d) {
		d = half
	}
	return d
}

// shrinkBytes is the byte-level shrinker: truncation, then deletion of the
// bytes of whole middle ops, then bisection of single bytes toward zero,
// then deletion again if bisection changed anything.
// fails reports whether an input still fails the same way, and splitsOf
// returns the offsets of an input's ops up to the failing one, as an
// attempt; attempts counts both and bounds each phase.
func shrinkBytes(data []byte, attempts *int, fails func([]byte) bool, splitsOf func([]byte) []int) []byte {
	// Truncation: halve, then trim single bytes.
	stop := *attempts + 200
	for len(data) > 0 && *attempts < stop {
		cut := data[:len(data)/2]
		if !fails(cut) {
			break
		}
		data = cut
	}
	for len(data) > 0 && *attempts < stop && fails(data[:len(data)-1]) {
		data = data[:len(data)-1]
	}

	// Chunk deletion: drop whole middle ops, last to first, so a
	// failure needing only its first and final ops shrinks past what
	// truncation alone can reach. Deleting a chunk changes how the rest
	// decodes, so the op boundaries are recomputed after each success.
	// The boundary replay itself runs as a shrink attempt. This phase
	// gets its own budget rather than the tail of truncation's: it is
	// the one that reaches failures truncation cannot.
	deleteOps := func() {
		for stop := *attempts + 80; *attempts < stop; {
			splits := splitsOf(data)
			deleted := false
			for i := len(splits) - 2; i >= 0 && *attempts < stop; i-- {
				cut := slices.Concat(data[:splits[i]], data[splits[i+1]:])
				if len(cut) < len(data) && fails(cut) {
					data = cut
					deleted = true
					break
				}
			}
			if !deleted {
				break
			}
		}
	}
	deleteOps()

	// Value bisection: walk each byte toward zero while the input
	// keeps failing, trying zero first and then repeated halving down
	// to 1 (zero itself was just proven to pass, so halving stops
	// above it).
	bisected := data
	stop = *attempts + 100
	for i := 0; i < len(data) && *attempts < stop; i++ {
		try := func(v byte) bool {
			edited := slices.Clone(data)
			edited[i] = v
			if fails(edited) {
				data = edited
				return true
			}
			return false
		}
		if data[i] == 0 || try(0) {
			continue
		}
		for data[i] > 1 && *attempts < stop && try(data[i]/2) {
		}
	}

	// Lowering a byte can end an op early, so that the rest of its bytes
	// decode as a new op after it that fails alone. Chunk deletion runs
	// again to delete the op left in front.
	if !bytes.Equal(data, bisected) {
		deleteOps()
	}
	return data
}

// writeCorpusFile saves data as a seed corpus file for the named fuzz
// target, in the format go test replays from testdata/fuzz.
func writeCorpusFile(target string, data []byte) (string, error) {
	return fuzzfile.Write(filepath.Join("testdata", "fuzz", target), data)
}

// readCorpusFile reads a seed corpus file holding the single []byte
// value a Machine target takes.
func readCorpusFile(path string) ([]byte, error) {
	return fuzzfile.Read(path)
}
