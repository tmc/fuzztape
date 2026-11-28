// Package stats counts how often a fuzztape machine's ops actually run.
//
// A stateful property test can silently stop testing anything — every
// op of one kind rejected, or never selected. Wrapping a machine's ops
// with [Wrap] and logging the [Report] turns that silence into either
// genuine confidence or a visible gap in the machine's reach.
package stats

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/tmc/fuzztape"
)

// A Report accumulates per-op counts across every input the wrapped
// ops run under, in this process. Methods are safe for concurrent use.
type Report struct {
	mu       sync.Mutex
	names    []string
	applied  []int
	rejected []int
}

// Wrap returns a copy of ops whose Apply functions count applications
// and rejections in the returned Report. Everything else about the ops
// — names, weights, When gates, and how they consume the tape — is
// unchanged, so wrapping does not alter the corpus encoding.
//
// An op that ends by failing the test rather than by returning or
// rejecting is counted as rejected. That case is not worth
// distinguishing: the run is already over.
func Wrap[S any](ops []fuzztape.Op[S]) ([]fuzztape.Op[S], *Report) {
	r := &Report{
		names:    make([]string, len(ops)),
		applied:  make([]int, len(ops)),
		rejected: make([]int, len(ops)),
	}
	wrapped := make([]fuzztape.Op[S], len(ops))
	for i, op := range ops {
		r.names[i] = op.Name
		apply := op.Apply
		op.Apply = func(t *fuzztape.T, s S) {
			// Counted from a defer so that the rejection, which
			// unwinds the op, is observed without intercepting it.
			done := false
			defer func() {
				r.mu.Lock()
				if done {
					r.applied[i]++
				} else {
					r.rejected[i]++
				}
				r.mu.Unlock()
			}()
			apply(t, s)
			done = true
		}
		wrapped[i] = op
	}
	return wrapped, r
}

// Missing returns the names of ops that have never been applied,
// whether never selected or always rejected.
func (r *Report) Missing() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var missing []string
	for i, n := range r.applied {
		if n == 0 {
			missing = append(missing, r.names[i])
		}
	}
	return missing
}

// Log writes per-op applied and rejected counts to t and flags ops
// that never applied. It is typically called once after Machine.Run,
// or from a cleanup registered in Init. Both *testing.T (and
// testing.TB) and *fuzztape.T satisfy t.
func (r *Report) Log(t interface{ Logf(string, ...any) }) {
	if h, ok := t.(interface{ Helper() }); ok {
		h.Helper()
	}
	r.mu.Lock()
	applied, rejected := slices.Clone(r.applied), slices.Clone(r.rejected)
	r.mu.Unlock()
	for i, name := range r.names {
		note := ""
		if applied[i] == 0 {
			note = "\tNEVER APPLIED"
		}
		t.Logf("stats: %-20s applied %6d\trejected %6d%s", name, applied[i], rejected[i], note)
	}
}

// Check logs the counts as [Report.Log] does and then fails t with
// Errorf if any op was never applied. It is the usual end of a Run that
// wants every op exercised:
//
//	ops, report := stats.Wrap(m.Ops)
//	m.Ops = ops
//	m.Run(t, 2000)
//	report.Check(t)
func (r *Report) Check(t interface {
	Logf(string, ...any)
	Errorf(string, ...any)
}) {
	if h, ok := t.(interface{ Helper() }); ok {
		h.Helper()
	}
	r.Log(t)
	if missing := r.Missing(); len(missing) > 0 {
		t.Errorf("stats: ops never applied: %s", strings.Join(missing, ", "))
	}
}

// String returns the counts as a single line, for logs outside testing.
func (r *Report) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for i, name := range r.names {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s:%d/%d", name, r.applied[i], r.rejected[i])
	}
	return b.String()
}
