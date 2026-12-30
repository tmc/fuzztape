package faults

import (
	"math"
	"sync"

	"github.com/tmc/fuzztape"
)

// A Point injects an error at a call site, such as an RPC or a driver call.
// Call [Point.Check] where the real call would return its error.
// The zero Point is disarmed and ready to use.
// A Point is safe for concurrent use. Calls take effect in the order
// they acquire the point's lock. For reproducible failures, synchronize
// the callers so that the order is the same on replay.
type Point struct {
	mu     sync.Mutex
	err    error
	wait   int // calls to pass before firing
	sticky bool
	calls  int
}

// Check counts a call and returns the armed error if this call is the
// one it is armed for, or if a sticky fault has already fired. It
// returns nil otherwise.
func (p *Point) Check() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.wait > 0 {
		p.wait--
		return nil
	}
	err := p.err
	if !p.sticky {
		p.err = nil
	}
	return err
}

// Fail lets the next n calls to [Point.Check] pass, then returns err
// on the following call. If sticky is true, later calls also return err.
// Fail replaces any previous fault without resetting [Point.Calls].
// A negative n counts as zero.
// A nil err disarms the point.
func (p *Point) Fail(n int, err error, sticky bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err, p.wait, p.sticky = err, max(n, 0), sticky
}

// Disarm clears the fault without resetting the call count.
func (p *Point) Disarm() { p.Fail(0, nil, false) }

// Calls returns the number of calls Check has counted.
func (p *Point) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// FailOp returns an op that arms the [Point] selected by get.
// The tape chooses an error from errs, the number of calls to let pass
// (0 to maxWait), and whether the fault is sticky. A zero tape selects
// the first error for the next call only.
// FailOp panics if errs is empty or maxWait is negative or [math.MaxInt].
func FailOp[S any](name string, get func(S) *Point, maxWait int, errs ...error) fuzztape.Op[S] {
	mustErrs(errs)
	if maxWait < 0 || maxWait == math.MaxInt {
		panic("faults: FailOp with maxWait out of range")
	}
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			err := fuzztape.Pick(t.Tape, errs)
			n := t.IntN(maxWait + 1)
			get(s).Fail(n, err, t.Bool())
		},
	}
}
