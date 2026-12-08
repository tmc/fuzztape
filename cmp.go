package fuzztape

import "sync/atomic"

// Comparison hooks.
//
// Under -d=libfuzzer the compiler calls a runtime.libfuzzerTrace*
// function before every integer comparison and runtime.libfuzzerHook*
// before string ones; internal/fuzz/trace.go defines them as no-ops.
// The overlay internal/cmpoverlay writes replaces that file with one
// that calls through two variables cmphook.go declares and points at
// recordIntCmp and recordStrCmp. Without the overlay nothing calls them.

// An intCmp is one integer comparison. When isConst is set, a is the
// constant operand.
type intCmp struct {
	a, b    uint64
	size    uint8 // operand width in bytes: 1, 2, 4 or 8
	isConst bool
	pc      uint
}

// A strCmp is one string comparison.
type strCmp struct {
	a, b string
	pc   uint
}

// A cmpTrace is the comparisons one execution made.
type cmpTrace struct {
	ints []intCmp
	strs []strCmp
}

// maxCmpTrace caps the comparisons recorded per execution, so a tight
// loop cannot exhaust memory.
const maxCmpTrace = 4096

// cmpBusy guards the recorder. The hooks run on every goroutine, and
// under -gcflags=all=-d=libfuzzer the recorder is itself instrumented:
// its own comparisons call the hook again, which without the guard
// recurses until the stack overflows. Claiming cmpBusy compares no
// integer (CompareAndSwap is an intrinsic returning a bool), so a nested
// call, or a call from another goroutine while one records, returns at
// once, dropping that comparison.
var (
	cmpBusy      uint32
	cmpRecording uint32
	cmpCur       cmpTrace
)

func recordIntCmp(a, b uint64, size uint8, isConst bool, pc uint) {
	if !atomic.CompareAndSwapUint32(&cmpBusy, 0, 1) {
		return
	}
	if atomic.LoadUint32(&cmpRecording) != 0 && len(cmpCur.ints) < maxCmpTrace {
		cmpCur.ints = append(cmpCur.ints, intCmp{a, b, size, isConst, pc})
	}
	atomic.StoreUint32(&cmpBusy, 0)
}

func recordStrCmp(a, b string, pc uint) {
	if !atomic.CompareAndSwapUint32(&cmpBusy, 0, 1) {
		return
	}
	if atomic.LoadUint32(&cmpRecording) != 0 && len(cmpCur.strs) < maxCmpTrace {
		cmpCur.strs = append(cmpCur.strs, strCmp{a, b, pc})
	}
	atomic.StoreUint32(&cmpBusy, 0)
}

// startCmp starts recording comparisons, discarding any recorded.
func startCmp() {
	for !atomic.CompareAndSwapUint32(&cmpBusy, 0, 1) {
	}
	cmpCur = cmpTrace{}
	atomic.StoreUint32(&cmpRecording, 1)
	atomic.StoreUint32(&cmpBusy, 0)
}

// stopCmp stops recording and returns what was recorded.
func stopCmp() cmpTrace {
	for !atomic.CompareAndSwapUint32(&cmpBusy, 0, 1) {
	}
	atomic.StoreUint32(&cmpRecording, 0)
	tr := cmpCur
	cmpCur = cmpTrace{}
	atomic.StoreUint32(&cmpBusy, 0)
	return tr
}

// A cmpGuide turns the comparisons of passing cases into mutants.
type cmpGuide struct {
	// seen holds each comparison site's outcomes so far, keyed by
	// pc<<3 | isString<<2 | outcome, outcome 0 (equal), 1 (less) or
	// 2 (greater).
	seen map[uint64]bool
	// tried holds the comparisons already turned into mutants this
	// Run, keyed by cmpKey: one comparison yields mutants once.
	tried    map[uint64]bool
	recorded int // comparisons recorded, calibration included
	made     int // mutants made
}

// mutants returns the mutants to try from data, which decoded to log
// and made the comparisons in tr, and whether data was fresh: reached a
// new comparison outcome, or new code if fresh is already set. A fresh
// input yields mutants for all its comparisons; any other, only for
// comparisons at sites that have never come out equal.
func (c *cmpGuide) mutants(data []byte, log *choiceLog, tr cmpTrace, fresh bool) ([][]byte, bool) {
	c.recorded += len(tr.ints) + len(tr.strs)
	var unsolved cmpTrace
	for _, ic := range tr.ints {
		if c.outcome(ic.pc, 0, ic.a, ic.b) {
			fresh = true
		}
		if ic.a != ic.b && !c.seen[uint64(ic.pc)<<3] {
			unsolved.ints = append(unsolved.ints, ic)
		}
	}
	for _, sc := range tr.strs {
		o := uint64(0)
		switch {
		case sc.a < sc.b:
			o = 1
		case sc.a > sc.b:
			o = 2
		}
		if c.outcome(sc.pc, 4, o, 0) {
			fresh = true
		}
		if sc.a != sc.b && !c.seen[uint64(sc.pc)<<3|4] {
			unsolved.strs = append(unsolved.strs, sc)
		}
	}
	if log == nil {
		return nil, fresh
	}
	if !fresh {
		tr = unsolved
	}
	m := cmpMutants(data, log, c.untried(tr))
	c.made += len(m)
	return m, fresh
}

// untried returns the comparisons in tr not yet turned into mutants this
// Run, and marks them tried. A stateful machine repeats the same
// comparisons, of loop bounds, map sizes and model checks, in every
// case; without this each case would queue mutants for them again and
// starve the search of fresh inputs.
//
// The set is forgotten once it holds maxCmpTried keys, so a long Run's
// memory stays bounded; a comparison seen again after that yields
// mutants again.
func (c *cmpGuide) untried(tr cmpTrace) cmpTrace {
	if c.tried == nil || len(c.tried) >= maxCmpTried {
		c.tried = make(map[uint64]bool)
	}
	var out cmpTrace
	for _, ic := range tr.ints {
		k := cmpKey(ic.pc, 0, ic.a, ic.b)
		if ic.isConst {
			k = cmpKey(ic.pc, 1, ic.a, 0)
		}
		if !c.tried[k] {
			c.tried[k] = true
			out.ints = append(out.ints, ic)
		}
	}
	for _, sc := range tr.strs {
		k := cmpKey(sc.pc, 2, hashBytes([]byte(sc.a)), hashBytes([]byte(sc.b)))
		if !c.tried[k] {
			c.tried[k] = true
			out.strs = append(out.strs, sc)
		}
	}
	return out
}

// maxCmpTried bounds the comparisons untried remembers. A passing case of
// a stateful machine adds up to about ten; 2000 cases of a planted-bug example
// machines added at most 20,391.
const maxCmpTried = 1 << 16

// cmpKey identifies a comparison at pc of kind (0 integer, 1 integer
// against the constant a, 2 string hashes) between a and b.
func cmpKey(pc uint, kind, a, b uint64) uint64 {
	h := uint64(14695981039346656037)
	for _, v := range [...]uint64{uint64(pc), kind, a, b} {
		h = (h ^ v) * 1099511628211
	}
	return h
}

// outcome records the outcome of comparing a with b at pc (or, for a
// string comparison, kind 4 and the outcome in a) and reports whether
// it is new.
func (c *cmpGuide) outcome(pc uint, kind, a, b uint64) bool {
	o := a
	if kind == 0 {
		switch {
		case a == b:
			o = 0
		case a < b:
			o = 1
		default:
			o = 2
		}
	}
	k := uint64(pc)<<3 | kind | o
	if c.seen[k] {
		return false
	}
	c.seen[k] = true
	return true
}
