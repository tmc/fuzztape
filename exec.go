package fuzztape

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// An Outcome reports what happened when an op was selected.
type Outcome uint8

const (
	// Applied reports an op that returned without reporting a failure.
	Applied Outcome = iota
	// Rejected reports an op that called [T.Rejectf].
	Rejected
	// Failed reports an op whose Apply reported a failure or panicked.
	Failed
)

// String returns the name of the outcome ("applied", "rejected", or "failed").
func (o Outcome) String() string {
	switch o {
	case Applied:
		return "applied"
	case Rejected:
		return "rejected"
	case Failed:
		return "failed"
	default:
		return fmt.Sprintf("Outcome(%d)", o)
	}
}

// A Record describes one selected operation in a [Result].
type Record struct {
	// Name is the selected operation's name.
	Name string
	// Args is the value rendered by [NewRecordedOp]. It is empty for an
	// op that did not supply a renderer.
	Args string
	// Outcome reports whether the selected operation applied, rejected,
	// or failed.
	Outcome Outcome
	// Reason is the reason a [Rejected] op gave to [T.Rejectf], or
	// "panicked: v" for an op that panicked. It is empty otherwise; in
	// particular, an op that failed through [T.Errorf] leaves it empty,
	// because that failure is reported in [Result.Failure].
	Reason string
	// State is the state after the op, formatted with %v. It is recorded
	// when replaying seeds and tokens and when preparing the result for
	// [Machine.OnFailure]. It is empty during search and shrinking, in
	// results from [Machine.Exec] and [Machine.ExecTest], and for an
	// input whose Init called [T.OmitState].
	State string
}

// A Phase identifies the part of a machine that reported a failure.
type Phase string

const (
	// PhaseInit is the phase that constructs the system under test.
	PhaseInit Phase = "init"
	// PhaseApply is the phase that applies a selected op.
	PhaseApply Phase = "apply"
	// PhaseCheck is the phase that checks the invariant after an op.
	PhaseCheck Phase = "check"
	// PhaseCleanup is the phase that runs input cleanups.
	PhaseCleanup Phase = "cleanup"
)

// A Failure is the first failure reported while executing a machine.
//
// Op is -1 for [PhaseInit]. For [PhaseApply], it is the index of the failed record.
// For [PhaseCheck], it is the index of the record after which the check ran. For
// [PhaseCleanup], it is the last record's index, or -1 when no op applied. A panic
// is reported in the phase in which it was raised.
type Failure struct {
	Phase   Phase
	Op      int
	Message string

	// format and site identify the failure without its values: the
	// unexpanded format string and the file:line that reported it.
	// Message cannot serve, because the values in it are exactly what
	// shrinking is trying to change. They are unexported because they
	// are a shrinking heuristic, not a contract about failure identity.
	format string
	site   string
	// panicType is non-empty when the failure came from a recovered
	// panic (fmt.Sprintf("%T", panicVal)), so panics are grouped by
	// (Phase, site, panicType).
	panicType string
}

// isPanic reports whether f was recorded from a recovered panic.
func (f *Failure) isPanic() bool {
	return f != nil && f.panicType != ""
}

// Error formats f as an error string.
func (f *Failure) Error() string {
	if f == nil {
		return "<nil>"
	}
	if f.Op >= 0 {
		return fmt.Sprintf("%s (op %d): %s", f.Phase, f.Op, f.Message)
	}
	return fmt.Sprintf("%s: %s", f.Phase, f.Message)
}

// sameAs reports whether g is, for shrinking's purposes, the failure f
// is. Two failures match when they were reported from the same place
// with the same format string in the same phase; the op index is not
// part of it, because moving the failure earlier in the sequence is
// what shrinking does.
//
// This is a heuristic. Two genuinely different bugs reported through
// one shared helper — a table-driven checker that reports every
// mismatch with the same format — are indistinguishable to it unless the
// helper calls [T.Helper], and shrinking may cross from one to the other. It is strictly better than
// accepting any failure at all, which is what Go's own minimizer does
// (internal/fuzz/worker.go accepts a candidate if it returns an error
// when one was expected, whatever the error).
func (f *Failure) sameAs(g *Failure) bool {
	if f == nil || g == nil {
		return f == nil && g == nil
	}
	if f.isPanic() || g.isPanic() {
		return f.Phase == g.Phase && f.site == g.site && f.panicType == g.panicType
	}
	return f.Phase == g.Phase && f.format == g.format && f.site == g.site
}

// callsite returns the file:line that reported a failure: the first
// frame below the execution's Errorf or Fatalf that is not one of this
// package's reporting entry points and for which helper reports false.
//
// A fixed skip count cannot find it, because the path from T.Errorf and
// the path from an internal report are different depths. Skipping every
// frame in this package cannot either: a machine defined in fuzztape's
// own tests would then resolve to somewhere inside testing. So the rule
// names the functions that forward a report and stops at whatever
// called them.
func callsite(helper func(name string) bool) string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if !forwardsReports(f.Function) && !helper(f.Function) {
			return fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		if !more {
			return ""
		}
	}
}

// pkgPrefix is the prefix of this package's function names in a stack
// trace. It is derived rather than written out so that a fork built
// under another module path still recognizes its own frames.
var pkgPrefix = reflect.TypeFor[T]().PkgPath() + "."

// forwardsReports reports whether name is one of this package's
// functions that passes a failure along rather than raising it.
func forwardsReports(name string) bool {
	if !strings.HasPrefix(name, pkgPrefix) {
		return false
	}
	return strings.HasSuffix(name, ".Errorf") || strings.HasSuffix(name, ".Fatalf")
}

// panicSite returns the file:line that raised the panic being recovered:
// the first frame past the deepest runtime.gopanic that is not in the
// runtime, which skips the runtime's own raisers such as panicIndex and
// sigpanic. The deepest, because a deferred function that re-panics —
// apply does, for every panic that is not a rejection — raises a second
// panic above the first while the first's frames are still below it. It
// must be called from the deferred function that recovers, while the
// panicking frames are still on the stack.
//
// A panic is reported through one format string from one line here, so
// without its own site every panic would be the same failure to
// shrinking, and a nil dereference could shrink into an index out of
// range.
func panicSite() string {
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	site, raised := "", false
	for {
		f, more := frames.Next()
		switch {
		case f.Function == "runtime.gopanic":
			raised = true
		case raised && !strings.HasPrefix(f.Function, "runtime."):
			site, raised = fmt.Sprintf("%s:%d", f.File, f.Line), false
		}
		if !more {
			return site
		}
	}
}

// A Result is the history, op tape offsets, and first failure from
// [Machine.Exec]. Failure is nil when the machine passed.
//
// Splits holds the tape offsets at which the decoded ops begin, so that
// data[Splits[i]:Splits[i+1]] holds the bytes of op i, and cutting or
// splicing inputs at these offsets edits whole operations. A terminal
// offset past the last byte consumed is appended only when the sequence
// ended without reading past the end of the input. If the input ran out
// inside the last op, that op decoded part of itself from zeros past the
// end, and bytes appended there would be read by that op rather than
// start a new one, so the end of the input is not a boundary.
type Result struct {
	Records []Record
	Splits  []int
	Failure *Failure

	// targets is the highest score per label the input reported with
	// [T.Target], and targetOps is the 0-based op index where each label
	// last improved (-1 if in Init).
	targets   map[string]float64
	targetOps map[string]int

	// note is the trailing history line for a panic raised outside an
	// op, which has no record of its own to carry it.
	note string
}

// hasApplied reports whether at least one op in r applied without being
// rejected or failing. A passing case with no applied op was rejected
// (every selected op called Rejectf) or empty.
func (r Result) hasApplied() bool {
	for _, rec := range r.Records {
		if rec.Outcome == Applied {
			return true
		}
	}
	return false
}

// Exec runs data against a fresh system and returns its decoded history,
// op tape offsets, and first failure. It does not require a testing.T.
//
// Exec drives the same execution as [Machine.Run] and [Machine.Fuzz] — one
// decoder, so an input means the same sequence however it is run — but it
// creates no synctest bubble. A machine that sets [Machine.Bubble] must be
// run with [Machine.ExecTest] or inside a bubble the caller creates.
// Otherwise Exec reports a [PhaseInit] failure.
func (m Machine[S]) Exec(data []byte) Result {
	if m.Bubble && !inBubble() {
		return Result{Failure: &Failure{
			Phase:   PhaseInit,
			Op:      -1,
			Message: "fuzztape: Machine.Exec of a Bubble machine must run inside a synctest bubble",
		}}
	}
	return m.execResult(data, nil, nil)
}

// execResult keeps the public op offsets separate from the reducer's
// cuts, which can include spans inside an op or stop at a failure.
func (m Machine[S]) execResult(data []byte, cuts *[]int, log *choiceLog) Result {
	tape := New(data)
	if cuts != nil {
		tape.splits = new([]int)
	}
	var ops []int
	r := m.executeTape(tape, &ops, nil, log, "")
	r.Splits = ops
	if cuts != nil {
		*cuts = shrinkCuts(slices.Clone(ops), *tape.splits, r.Failure)
	}
	return r
}

// ExecTest runs data as [Machine.Exec] does. If [Machine.Bubble] is set,
// ExecTest runs the input in a new [synctest.Test] bubble. A goroutine
// left blocked when the bubble exits causes a [PhaseCleanup] failure.
// ExecTest returns failures in the result without failing t.
func (m Machine[S]) ExecTest(t *testing.T, data []byte) (r Result) {
	if !m.Bubble {
		return m.Exec(data)
	}
	var entered atomic.Bool
	defer catchBubbleFailure(&r, &entered)
	synctest.Test(t, func(*testing.T) {
		entered.Store(true)
		r = m.Exec(data)
	})
	return r
}

// inBubble reports whether the calling goroutine is in a synctest bubble.
// The synctest package has no direct query, but Wait panics outside a
// bubble; inside one, at the start of an input, it returns once the
// caller's other goroutines, if any, are durably blocked. Any panic from
// Wait counts as outside, including the one for a concurrent Wait in the
// same bubble, so Exec must not run concurrently with another Wait there.
func inBubble() (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	synctest.Wait()
	return true
}

// Shrink returns the smallest input it finds, starting from data, whose
// execution fails reports true of. It does not require a testing.T.
//
// A nil fails keeps an input when it fails as data does: in the same
// phase, reported from the same place with the same format string, or
// panicking with the same type at the same place. That is the rule
// [Machine.Run] shrinks by, and Shrink runs the same search, so Run and
// Shrink agree on what they return for a deterministic machine.
//
// A non-nil fails receives the same result as [Machine.Exec], including
// its own [Result.Splits] slice of op boundaries. As in Exec, [Record.State]
// is empty. Shrink may call fails more than once for the same input.
//
// Shrink bounds the number of attempts. It has no deadline and does
// not replay inputs to confirm a failure. If data does not satisfy fails,
// Shrink returns data. A machine that sets [Machine.Bubble] must be
// shrunk inside a bubble the caller creates; outside one, Shrink returns
// data.
func (m Machine[S]) Shrink(data []byte, fails func(Result) bool) []byte {
	return m.ShrinkWithObserver(data, fails, nil)
}

// ShrinkWithObserver is like [Machine.Shrink], but calls accepted each
// time the search replaces its best input. It omits the starting input,
// rejected candidates and rechecks. A smaller sequence of choices can
// take more bytes to encode.
//
// If accepted is non-nil, it runs synchronously before the next attempt
// and receives its own copy of the input. It is never called if the
// starting input does not satisfy fails or cannot be shrunk.
func (m Machine[S]) ShrinkWithObserver(data []byte, fails func(Result) bool, accepted func([]byte)) []byte {
	if m.Bubble && !inBubble() {
		return data
	}
	var attempt func([]byte, *[]int, *choiceLog) bool
	if fails == nil {
		want := m.exec1(data, nil, nil).Failure
		if want == nil {
			return data
		}
		attempt = func(d []byte, cuts *[]int, log *choiceLog) bool {
			return want.sameAs(m.exec1(d, cuts, log).Failure)
		}
	} else {
		attempt = func(d []byte, cuts *[]int, log *choiceLog) bool {
			return fails(m.execResult(d, cuts, log))
		}
		if !attempt(data, nil, nil) {
			return data
		}
	}
	return shrinkInput(data, attempt, func() bool { return false }, nil, accepted)
}

// exec1 runs one input outside a test, recording tape offsets in splits if it
// is non-nil and the choices it decodes in log if that is. It is the
// failure oracle shrink uses for an unbubbled machine.
func (m Machine[S]) exec1(data []byte, splits *[]int, log *choiceLog) Result {
	return m.execute(data, splits, nil, log, "")
}

// execute is exec1 that also counts the input in h, if h is non-nil, and
// gives the ops' [T.Name] name.
func (m Machine[S]) execute(data []byte, splits *[]int, h *health, log *choiceLog, name string) Result {
	tape := New(data)
	if splits == nil {
		return m.executeTape(tape, nil, h, log, name)
	}
	// Only the reducer requests cuts within an op. Public callers
	// collect op offsets directly from executeTape.
	var spans []int
	tape.splits = &spans
	result := m.executeTape(tape, splits, h, log, name)
	*splits = shrinkCuts(*splits, spans, result.Failure)
	return result
}

// shrinkCuts reuses ops for the sorted set of possible deletion points.
func shrinkCuts(ops, spans []int, f *Failure) []int {
	// A failure index counts ops, not nested spans. Keep the failing
	// op intact and let the reducer cut only before it.
	if f != nil {
		ops = ops[:min(len(ops), max(f.Op+1, 0))]
		if len(ops) == 0 {
			return nil
		}
		i, _ := slices.BinarySearch(spans, ops[len(ops)-1])
		spans = spans[:i]
	}

	if len(spans) != 0 {
		ops = append(ops, spans...)
		slices.Sort(ops)
		ops = slices.Compact(ops)
	}
	return ops
}

func (m Machine[S]) executeTape(tape *Tape, splits *[]int, h *health, log *choiceLog, name string) Result {
	var result Result
	r := &execReporter{name: name}
	if log != nil {
		r.notes = log.notes
	}
	e := &execution[S]{reporter: r, result: &result, phase: PhaseInit, op: -1, health: h}
	defer r.removeDirs()
	tape.log = log
	m.exec(&T{Tape: tape, report: e}, e, splits)
	return result
}

// fatal ends a sequence after T.Fatalf reports its failure outside a test,
// where there is no testing.TB to end it with a Goexit.
type fatal struct{}

// An execution accumulates the history and first failure of one input. It is
// the reporter T reports through, so that every failure is attributed to a
// phase and a record before being forwarded to the underlying reporter —
// a testing.TB under a test, and a temp-dir keeper under [Machine.Exec].
type execution[S any] struct {
	reporter

	// mu guards the fields a failure touches. T.Errorf is the
	// documented way for a goroutine the op started to report, so fail
	// runs concurrently with the sequence goroutine advancing to the
	// next op.
	mu     sync.Mutex
	result *Result
	// stacks reports whether a panic is reported with the stack it was
	// raised on. Only a test has anywhere to print one.
	stacks bool
	phase  Phase
	op     int
	// failed reports whether the current phase reported a failure. It is
	// reset per phase, unlike Result.Failure, which keeps the first.
	failed bool
	record *Record
	// helpers holds the names of the functions marked by T.Helper.
	helpers map[string]bool
	// health, if non-nil, counts what the sequence did for Run's health
	// checks.
	health *health
}

// markHelper records that the function named name is a helper, whose
// frames callsite skips.
func (e *execution[S]) markHelper(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.helpers == nil {
		e.helpers = make(map[string]bool)
	}
	e.helpers[name] = true
}

func (e *execution[S]) isHelper(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.helpers[name]
}

// fail records a failure raised at site against the current phase without
// reporting it. Result.Failure keeps the first one; failed is per phase.
func (e *execution[S]) fail(site, format string, args ...any) {
	e.failWith(site, "", format, args...)
}

func (e *execution[S]) failWith(site, panicType, format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failed = true
	if e.phase == PhaseApply && e.record != nil {
		e.record.Outcome = Failed
	}
	if e.result.Failure == nil {
		e.result.Failure = &Failure{
			Phase:     e.phase,
			Op:        e.op,
			Message:   fmt.Sprintf(format, args...),
			format:    format,
			site:      site,
			panicType: panicType,
		}
	}
}

func (e *execution[S]) Errorf(format string, args ...any) {
	if tb := e.testingTB(); tb != nil {
		tb.Helper()
	}
	e.fail(callsite(e.isHelper), format, args...)
	e.reporter.Errorf(format, args...)
}

func (e *execution[S]) Fatalf(format string, args ...any) {
	if tb := e.testingTB(); tb != nil {
		tb.Helper()
	}
	e.fail(callsite(e.isHelper), format, args...)
	e.reporter.Fatalf(format, args...)
}

// where names the part of the machine currently running, for a panic message
// and for the history line that reports it.
func (e *execution[S]) where() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.whereLocked()
}

func (e *execution[S]) whereLocked() string {
	switch e.phase {
	case PhaseApply:
		if e.record != nil {
			return e.record.Name
		}
		return "Apply"
	case PhaseCheck:
		if e.record != nil {
			return "Check after " + e.record.Name
		}
		return "Check"
	case PhaseCleanup:
		return "cleanup"
	default:
		return "Init"
	}
}

// panicked reports a panic raised at site as an ordinary failure of the
// current phase.
func (e *execution[S]) panicked(r any, site string) {
	e.mu.Lock()
	where := e.whereLocked()
	if e.phase == PhaseApply && e.record != nil {
		e.record.Outcome = Failed
		e.record.Reason = fmt.Sprintf("panicked: %v", r)
	} else {
		e.result.note = fmt.Sprintf("%s (panicked: %v)", where, r)
	}
	// Cleanups run while the panic is still unwinding, so a failure they
	// reported has already claimed Result.Failure even though the panic
	// happened first. The panic is the primary occurrence: drop the
	// cleanup's claim so the first failure is the one that caused the
	// rest. A panic raised inside a cleanup keeps its own attribution,
	// because then this is the cleanup phase too.
	if f := e.result.Failure; f != nil && f.Phase == PhaseCleanup && e.phase != PhaseCleanup {
		e.result.Failure = nil
	}
	e.mu.Unlock()
	// The failure is recorded without the stack, so that a panic has
	// one identity whether or not it was reported with one: Run finds
	// a failure under the test, with stacks, and replays it outside.
	panicType := fmt.Sprintf("%T", r)
	format, args := "fuzztape: %s panicked: %v", []any{where, r}
	e.failWith(site, panicType, format, args...)
	if e.stacks {
		// The stack is captured here, at the recover, where the
		// panicking frames are still on it.
		format, args = format+"\n\n%s", append(args, debug.Stack())
	}
	e.reporter.Errorf(format, args...)
}

// applied renders the history as the op-sequence lines a failing input logs.
func (e *execution[S]) applied() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := formatRecords(e.result.Records)
	if e.result.note != "" {
		out = append(out, e.result.note)
	}
	return out
}

// formatRecords renders records as the op-sequence lines a failing input
// logs.
func formatRecords(records []Record) []string {
	out := make([]string, 0, len(records)+1)
	for _, r := range records {
		name := r.Name
		if r.Args != "" {
			name += "(" + r.Args + ")"
		}
		switch {
		case r.Outcome == Rejected:
			out = append(out, name+" (rejected: "+r.Reason+")")
		case r.Reason != "":
			out = append(out, name+" ("+r.Reason+")")
		default:
			out = append(out, name)
		}
	}
	return out
}

// opSequence renders the op sequence a failing input logs: a count of
// records, then one line per record, with its post-op state if states
// is set, then the note of a panic raised outside an op. A panic note
// is not an op, so it is not counted.
func opSequence(r Result, states bool) string {
	var lines []string
	if states {
		lines = formatRecordsWithStates(r.Records)
	} else {
		lines = formatRecords(r.Records)
	}
	if r.note != "" {
		lines = append(lines, r.note)
	}
	s := fmt.Sprintf("op sequence (%d ops)", len(r.Records))
	if len(lines) > 0 {
		s += ":\n\t" + strings.Join(lines, "\n\t")
	}
	return s
}

// safeFormatState formats s with %v, recovering any panic raised by a
// custom String or Format method on a nil or zero value.
func safeFormatState(s any) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = fmt.Sprintf("<panic formatting state: %v>", r)
		}
	}()
	return fmt.Sprintf("%v", s)
}

// formatRecordsWithStates renders records with 0-based indices and their
// post-op states, for the op sequence of a reported failure.
func formatRecordsWithStates(records []Record) []string {
	lines := formatRecords(records)
	out := make([]string, len(lines))
	for i, line := range lines {
		st := strings.TrimRight(records[i].State, "\r\n")
		switch {
		case st == "":
			out[i] = fmt.Sprintf("%d: %s", i, line)
		case !strings.Contains(st, "\n"):
			out[i] = fmt.Sprintf("%d: %s => %s", i, line, st)
		default:
			var b strings.Builder
			fmt.Fprintf(&b, "%d: %s", i, line)
			for j, sl := range strings.Split(st, "\n") {
				if j == 0 {
					b.WriteString("\n\t    => ")
				} else {
					b.WriteString("\n\t       ")
				}
				b.WriteString(sl)
			}
			out[i] = b.String()
		}
	}
	return out
}

// exec decodes data into one operation sequence and applies it, checking the
// invariant after every applied op and recording each selection in e. If
// splits is non-nil it records each op's starting tape offset, plus a final
// offset past the last byte consumed — that last one only when the sequence
// ended without reading past the end of the input.
//
// It is the whole execution: [Machine.Run], [Machine.Fuzz], [Machine.Exec],
// and [Machine.ExecTest] all reach it, differing only in the reporter e
// wraps and in what they do with the result.
func (m Machine[S]) exec(t *T, e *execution[S], splits *[]int) {
	// A panic in the system under test — an index out of range, a nil
	// dereference, a closed channel — is the most common thing a fuzz
	// target finds, so it is converted here into an ordinary failure
	// rather than allowed to kill the process. Everything the rest of
	// the package does with a failure then applies to it: the op
	// sequence is logged, the input is shrunk, and the shrunk input is
	// saved as a seed. Under a test Fatalf ends a sequence with a
	// Goexit, which is not a panic, so it is unaffected; outside one it
	// unwinds with fatal, which is swallowed here because Errorf has
	// already recorded the failure. Rejectf's panic is unwound by apply
	// below this.
	//
	// This is registered before every other defer here, so it runs
	// after them: the panic is recovered only once the cleanups have
	// run and, under Bubble, only inside the bubble, where a recover
	// still leaves the exit check to report anything left blocked.
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if _, isFatal := r.(fatal); isFatal {
			return
		}
		if _, isReject := r.(rejected); isReject {
			e.Errorf("fuzztape: Rejectf called outside an op, in %s", e.where())
			return
		}
		e.panicked(r, panicSite())
	}()
	// Cleanups run before this function returns, so a failure they
	// report still lands inside the op-sequence logging in runTape and
	// is shrunk like any other. They are registered first, and so run
	// last, after the final tape offset is recorded.
	defer func() {
		// A panic raised while the cleanups run belongs to them, not to
		// the last op; one that was already unwinding keeps its own
		// attribution, because runCleanups returns normally under it
		// and the phase is restored below.
		// An op that ended the sequence — by Fatalf or a panic — left
		// its span open.
		t.closeSpans(0)
		if t.log != nil {
			t.log.swarm = nil
			t.log.bias = nil
			e.mu.Lock()
			t.log.targetOps = e.result.targetOps
			e.mu.Unlock()
		}
		e.mu.Lock()
		phase, op := e.phase, e.op
		e.phase, e.op = PhaseCleanup, len(e.result.Records)-1
		e.mu.Unlock()
		t.runCleanups()
		e.mu.Lock()
		e.phase, e.op = phase, op
		e.mu.Unlock()
	}()
	if err := m.validate(); err != nil {
		e.Errorf("%s", err)
		return
	}
	if splits != nil {
		// The terminal offset is recorded only when the sequence ended
		// without running off the end of the input. If the tape ran
		// out inside the last operation, that operation decoded part
		// of itself from zeros past the end, so its "end" is not a
		// boundary: bytes appended there are read by that operation,
		// not by a new one, and a caller grafting at it would silently
		// mutate the operation before the graft rather than extend the
		// sequence.
		defer func() {
			if !t.Tape.overrun() {
				*splits = append(*splits, t.Pos())
			}
		}()
	}
	t.record = func(args string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.phase == PhaseApply && e.record != nil {
			e.record.Args = args
		}
	}

	maxOps := m.MaxOps
	if maxOps <= 0 {
		maxOps = 64
	}
	if t.log != nil {
		t.log.prealloc(len(t.Tape.data), maxOps)
	}

	e.mu.Lock()
	e.phase, e.op = PhaseInit, -1
	e.mu.Unlock()
	// Init's draws are a span of their own, always the first, so that
	// the top-level spans after it are exactly the ops.
	t.startSpan("Init")
	s := m.Init(t)
	t.closeSpans(0)
	// Snapshot the state after each op, including one that ends the
	// sequence with Fatalf or a panic.
	var snapshot func()
	if t.log != nil && t.log.states && !t.omitState {
		stated := 0
		snapshot = func() {
			st := safeFormatState(s)
			e.mu.Lock()
			e.record.State = st
			e.mu.Unlock()
			stated++
		}
		defer func() {
			if stated < len(e.result.Records) {
				snapshot()
			}
		}()
	}
	h := e.health
	for step := range maxOps {
		if t.Done() {
			// Init consumed the whole input, or ran past it: no op
			// decodes from it.
			if h != nil && step == 0 {
				h.caseOverrun = true
			}
			return
		}
		enabled := make([]int, 0, len(m.Ops))
		total := 0
		for i := range m.Ops {
			op := &m.Ops[i]
			if op.When == nil || op.When(s) {
				enabled = append(enabled, i)
				total += max(op.Weight, 1)
				if h != nil {
					h.enabled[i]++
				}
			}
		}
		if len(enabled) == 0 {
			if h != nil && step == 0 {
				h.caseStuck = true
			}
			return
		}
		if splits != nil {
			*splits = append(*splits, t.Pos())
		}
		if t.log != nil && t.log.swarm != nil {
			sw := t.log.swarm
			if step > 0 && sw.rng.Intn(50) == 0 {
				sw.rerandomize()
			}
			if p := t.Pos(); p < len(t.Tape.data) {
				var encBuf [9]byte
				if enc, ok := swarmSelect(sw, m.Ops, enabled, total, encBuf[:0]); ok && p+len(enc) <= len(t.Tape.data) {
					copy(t.Tape.data[p:], enc)
				}
			}
		}
		// The op's span starts at the choice that selects it, so
		// that deleting the span deletes the whole op.
		start := t.mark()
		w := t.IntN(total)
		var idx int
		for _, i := range enabled {
			w -= max(m.Ops[i].Weight, 1)
			if w < 0 {
				idx = i
				break
			}
		}
		op := &m.Ops[idx]
		t.startSpanAt(op.Name, start)
		if t.log != nil && t.log.reuse != nil {
			t.log.reuse.op(t.Tape, op.Name)
		}

		e.mu.Lock()
		e.result.Records = append(e.result.Records, Record{Name: op.Name, Outcome: Applied})
		e.record = &e.result.Records[len(e.result.Records)-1]
		e.phase, e.op, e.failed = PhaseApply, len(e.result.Records)-1, false
		e.mu.Unlock()
		var reason string
		var ok bool
		if trace.IsEnabled() {
			trace.WithRegion(context.Background(), "fuzztape.op/"+op.Name, func() {
				reason, ok = apply(t, op, s)
			})
		} else {
			reason, ok = apply(t, op, s)
		}
		t.closeSpans(0)
		if t.log != nil {
			e.mu.Lock()
			t.log.targetOps = e.result.targetOps
			e.mu.Unlock()
		}
		e.mu.Lock()
		if !ok {
			if !e.failed {
				e.record.Outcome = Rejected
			}
			e.record.Reason = reason
		}
		e.mu.Unlock()
		if snapshot != nil {
			snapshot()
		}
		if h != nil {
			h.selected[idx]++
			if ok {
				h.applied[idx]++
				h.caseApplied++
			} else {
				h.rejected[idx]++
			}
			if step == 0 && t.Tape.overrun() {
				h.caseOverrun = true
			}
		}
		if !ok {
			continue
		}
		if m.Check != nil {
			e.mu.Lock()
			e.phase, e.failed = PhaseCheck, false
			e.mu.Unlock()
			if trace.IsEnabled() {
				trace.WithRegion(context.Background(), "fuzztape.check", func() {
					m.Check(t, s)
				})
			} else {
				m.Check(t, s)
			}
		}
	}
}

// execReporter is the reporter an execution wraps outside a test. It reports
// nothing itself: the execution has already recorded the failure, and there
// is no test log to write to. Its one job is the temporary directories
// [T.TempDir] hands out, which no testing.TB is present to remove.
type execReporter struct {
	mu    sync.Mutex
	name  string
	dirs  []string
	notes *[]string // if non-nil, where Logf appends
}

func (r *execReporter) Cleanup(func()) {}

func (r *execReporter) Errorf(string, ...any) {}

func (r *execReporter) Fatalf(string, ...any) { panic(fatal{}) }

func (r *execReporter) Logf(format string, args ...any) {
	if r.notes == nil {
		return
	}
	r.mu.Lock()
	*r.notes = append(*r.notes, fmt.Sprintf(format, args...))
	r.mu.Unlock()
}

func (r *execReporter) Name() string { return r.name }

func (r *execReporter) testingTB() testing.TB { return nil }

func (r *execReporter) TempDir() string {
	dir, err := os.MkdirTemp("", "fuzztape-")
	if err != nil {
		// Reported through the reporter rather than the execution: this
		// is the reporter's own failure, not the phase's.
		panic(fmt.Sprintf("fuzztape: create temp dir: %v", err))
	}
	r.mu.Lock()
	r.dirs = append(r.dirs, dir)
	r.mu.Unlock()
	return dir
}

func (r *execReporter) removeDirs() {
	r.mu.Lock()
	dirs := r.dirs
	r.dirs = nil
	r.mu.Unlock()
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.RemoveAll(dirs[i])
	}
}
