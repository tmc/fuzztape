// Package linear checks that a concurrent history is linearizable.
//
// The model subpackage compares a system under test against a reference
// one operation at a time, which settles correctness only while
// operations do not overlap. Once they do, "what should this have
// returned?" stops having a single answer: two concurrent withdrawals
// may legitimately observe either order, and a test that demands one of
// them reports failures that are not bugs.
//
// Linearizability is the property that replaces it. A history is
// linearizable if there is some sequential order of its operations that
// the reference implementation accepts, and that respects real time:
// an operation that returned before another was called must come first.
// Anything else the implementation is free to do.
//
// A [History] records when each operation was called and when it
// returned; [Assert] searches for a valid order and fails the test with
// the recorded history when none exists. The search is the Wing and
// Gong algorithm — depth-first over the operations that could go next,
// memoized on the set of operations remaining and the reference state
// reached, which is what keeps an exponential search tractable at the
// sizes a bounded op sequence produces.
//
// Use it with the sched subpackage. Overlapping operations only arise
// if something interleaves them, and a tape-driven scheduler makes that
// interleaving reproducible, so a linearizability violation shrinks to
// the shortest schedule that causes it rather than appearing once and
// never again.
package linear

import (
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/tmc/fuzztape"
)

// maxOps bounds a history, because the search tracks the remaining
// operations as a bit set and its cost is exponential in the number
// that genuinely overlap.
const maxOps = 64

// An Op is one recorded operation: its arguments, its result, and the
// interval over which it ran. Obtain an Op from [History.Start] and end
// it with [Op.Done].
type Op[I, O any] struct {
	name string
	in   I
	out  O

	expect    O
	hasExpect bool

	h          *History[I, O]
	start, end int
}

// A History records the operations a system under test performed and
// the intervals over which they ran. The zero History is ready to use.
// Methods are safe for concurrent use.
type History[I, O any] struct {
	mu    sync.Mutex
	clock int
	ops   []*Op[I, O]
}

// Start records the call of an operation and returns it. The caller
// must record the result with [Op.Done] when the operation returns.
//
// An operation that is never completed — a goroutine still in flight
// when the sequence ends — may be linearized anywhere after its call.
// That is what the definition requires: it may have taken effect and it
// may not, and no result was observed, so nothing about it can be
// contradicted. The search tries it both ways; see [Step].
func (h *History[I, O]) Start(name string, in I) *Op[I, O] {
	h.mu.Lock()
	defer h.mu.Unlock()
	op := &Op[I, O]{name: name, in: in, h: h, start: h.clock, end: math.MaxInt}
	h.clock++
	h.ops = append(h.ops, op)
	return op
}

// Done records the result of an operation and the moment it returned.
// It panics if op was not returned by [History.Start] or if Done has
// already been called on op.
func (op *Op[I, O]) Done(out O) {
	if op.h == nil {
		panic("linear: Done called on Op not returned by History.Start")
	}
	op.h.mu.Lock()
	defer op.h.mu.Unlock()
	if !op.pending() {
		panic("linear: Done called more than once on the same Op")
	}
	op.out = out
	op.end = op.h.clock
	op.h.clock++
}

// Expect records the result op would have returned had it taken effect,
// without completing it. A pending operation that did take effect is
// offered to [Step] with this result instead of the zero Out, so a
// mutating operation whose legal result is non-zero (Withdraw returning
// true, a CAS returning true) is not rejected for returning the zero
// value. The operation stays pending: it may still be linearized as
// having had no effect. Expect has no effect on a completed operation.
// It panics if op was not returned by [History.Start].
func (op *Op[I, O]) Expect(out O) {
	if op.h == nil {
		panic("linear: Expect called on Op not returned by History.Start")
	}
	op.h.mu.Lock()
	defer op.h.mu.Unlock()
	if op.pending() {
		op.expect, op.hasExpect = out, true
	}
}

// result returns the result to offer step for op.
func (op *Op[I, O]) result() O {
	if op.pending() && op.hasExpect {
		return op.expect
	}
	return op.out
}

// pending reports whether the operation never returned.
func (op *Op[I, O]) pending() bool { return op.end == math.MaxInt }

// snapshot copies the recorded ops by value under h.mu so Check,
// Assert, and String never race with concurrent Start or Done calls.
func (h *History[I, O]) snapshot() []Op[I, O] {
	h.mu.Lock()
	defer h.mu.Unlock()
	ops := make([]Op[I, O], len(h.ops))
	for i, op := range h.ops {
		ops[i] = *op
	}
	return ops
}

// Len returns the number of operations recorded.
func (h *History[I, O]) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.ops)
}

// String returns the history as one line per operation, in call order,
// marking any that never returned.
func (h *History[I, O]) String() string {
	return formatOps(h.snapshot())
}

func formatOps[I, O any](ops []Op[I, O]) string {
	var b strings.Builder
	for i := range ops {
		op := &ops[i]
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		if op.pending() {
			fmt.Fprintf(&b, "\t[%d, pending) %s(%+v)", op.start, op.name, op.in)
			continue
		}
		fmt.Fprintf(&b, "\t[%d, %d) %s(%+v) = %+v", op.start, op.end, op.name, op.in, op.out)
	}
	return b.String()
}

// A Step applies one operation to the reference state, reporting
// whether the recorded result was legal there and, if so, the state
// that follows. Returning false means this operation cannot be
// linearized at this point; the search will try it elsewhere. The
// returned state is read only when ok is true, so a Step is free to
// return anything alongside false.
//
// An operation still pending at the end of the history is offered to
// step with the zero Out, because no result was observed for it,
// unless the caller named the result it would have returned with
// [Op.Expect]; an operation whose legal result is not the zero Out,
// such as a Withdraw that returns true, needs that. A step that
// rejects that result is not taken to mean the operation cannot go
// there: the search also tries the same point with the operation
// having had no effect at all.
type Step[S, I, O any] func(s S, in I, out O) (next S, ok bool)

// Check reports whether the history has a linearization under step
// starting from init, and returns the order it found. The state type
// must be comparable, because the search memoizes on it; a state that
// is not naturally comparable should be projected onto one that is —
// a string, an array, a hash.
//
// It panics on a history of more than 64 operations, which the search
// cannot represent. Returning false for one would be indistinguishable
// from a real violation, and the length of a history is a property of
// the test rather than of the system under test: lower Machine.MaxOps.
// [Assert] reports the same condition as a test failure instead.
//
// It also panics if the search visits more than 1,000,000 distinct
// points (remaining operations and state) without an answer, which
// takes many overlapping operations over a large state space. Giving
// up decides nothing, so it is not reported as false either. [Assert]
// logs it and passes instead.
func Check[S comparable, I, O any](h *History[I, O], init S, step Step[S, I, O]) (order []string, ok bool) {
	ops := h.snapshot()
	if len(ops) > maxOps {
		panic(fmt.Sprintf("linear: history has %d operations, over the %d the search supports", len(ops), maxOps))
	}
	order, ok, err := check(ops, init, step)
	if err != nil {
		panic(err.Error())
	}
	return order, ok
}

// maxSteps bounds the work of one search, counted in distinct
// (remaining operations, state) points visited. Memoization keeps
// ordinary histories far below it; a history of many overlapping
// operations over a large state space does not, and would otherwise
// hang the test and every shrink attempt that follows.
const maxSteps = 1_000_000

var errTooManySteps = fmt.Errorf("linear: search gave up after %d steps; lower Machine.MaxOps or reduce overlap", maxSteps)

func check[S comparable, I, O any](ops []Op[I, O], init S, step Step[S, I, O]) (order []string, ok bool, err error) {
	if len(ops) == 0 {
		return nil, true, nil
	}
	var mask uint64 = 1<<len(ops) - 1
	s := &searcher[S, I, O]{ops: ops, step: step, seen: map[memo[S]]bool{}}
	s.order = make([]string, 0, len(ops))
	if !s.search(mask, init) {
		if s.steps > maxSteps {
			return nil, false, errTooManySteps
		}
		return nil, false, nil
	}
	return s.order, true, nil
}

// memo keys the search on what is left to linearize and the reference
// state reached, which is the whole of the remaining subproblem.
type memo[S comparable] struct {
	mask  uint64
	state S
}

// searcher holds one search's inputs, memo, and progress.
type searcher[S comparable, I, O any] struct {
	ops   []Op[I, O]
	step  Step[S, I, O]
	seen  map[memo[S]]bool
	order []string
	steps int
}

// search is the Wing and Gong depth-first search: at each point it
// tries every operation that could legally be linearized next, which
// is every remaining operation called before the earliest remaining
// return. Anything called later must wait, because an operation that
// returned before it was called has to precede it.
func (s *searcher[S, I, O]) search(mask uint64, state S) bool {
	if mask == 0 {
		return true
	}
	k := memo[S]{mask, state}
	if s.seen[k] {
		return false
	}
	s.seen[k] = true
	if s.steps++; s.steps > maxSteps {
		return false
	}

	ops := s.ops
	earliestReturn := math.MaxInt
	for i := range ops {
		if mask&(1<<i) != 0 && ops[i].end < earliestReturn {
			earliestReturn = ops[i].end
		}
	}
	for i := range ops {
		op := &ops[i]
		if mask&(1<<i) == 0 || op.start > earliestReturn {
			continue
		}
		rest := mask &^ (1 << i)
		s.order = append(s.order, op.name)
		if next, ok := s.step(state, op.in, op.result()); ok && s.search(rest, next) {
			return true
		}
		s.order = s.order[:len(s.order)-1]
		if s.steps > maxSteps {
			return false
		}
		// A pending operation was never observed to return, so the
		// definition allows two things, and both have to be tried. It
		// may have taken effect — the branch above, which asks step
		// about the result given to [Op.Expect], or the zero Out if
		// none was. Or it may not
		// have taken effect at all, leaving the state untouched, which
		// is what this branch tries; the operation then linearizes
		// nowhere and does not appear in the order. Neither uses the
		// state a step that reported false returned: [Step] leaves
		// that undefined.
		if op.pending() && s.search(rest, state) {
			return true
		}
	}
	return false
}

// Assert fails the test unless the history is linearizable under step.
// The failure carries the whole history, because the operation that
// cannot be placed is rarely the operation at fault.
//
// Call it from a [fuzztape.Machine] Check, or from a cleanup registered
// in Init so that it runs once the sequence has settled.
//
// If the search gives up at the bound described under [Check], Assert
// logs that the history is undecided and returns without failing: a
// history too large to search says nothing about the system, and
// failing would have the shrinker hunt for the smallest history that
// is still too large. Lower Machine.MaxOps to have such histories
// checked.
func Assert[S comparable, I, O any](t *fuzztape.T, h *History[I, O], init S, step Step[S, I, O]) {
	t.Helper()
	ops := h.snapshot()
	if len(ops) > maxOps {
		t.Fatalf("linear: history has %d operations, over the %d the search supports; lower Machine.MaxOps",
			len(ops), maxOps)
	}
	_, ok, err := check(ops, init, step)
	if err != nil {
		t.Logf("%v; history undecided:\n%s", err, formatOps(ops))
		return
	}
	if !ok {
		t.Fatalf("linear: no sequential order explains this history:\n%s", formatOps(ops))
	}
}
