package fuzztape

import (
	"bytes"
	"cmp"
	"errors"
	"slices"
)

// shrinkFlag is the -fuzztape.shrink setting. Set to "bytes", it makes
// Run shrink with the byte passes alone, as it did before the choice
// shrinker became the default.
var shrinkFlag = func() *shrinkValue {
	v := new(shrinkValue)
	setting("shrink", "how fuzztape shrinks a failing input: \"choices\" (the default) edits the choices it decoded to, \"bytes\" runs the byte passes alone", v)
	return v
}()

// A shrinkValue is the -fuzztape.shrink setting. Its zero value is
// "choices".
type shrinkValue struct{ bytes bool }

func (v *shrinkValue) String() string {
	if v.bytes {
		return "bytes"
	}
	return "choices"
}

func (v *shrinkValue) Set(s string) error {
	switch s {
	case "choices":
		v.bytes = false
	case "bytes":
		v.bytes = true
	default:
		return errors.New("want \"choices\" or \"bytes\"")
	}
	return nil
}

// choiceBudget is how many attempts the choice passes may make without
// finding a smaller input before the byte passes run as a fallback. Each
// smaller input found renews it, up to choiceMaxAttempts in all: a long
// failing input needs many small steps, each of which costs a few
// hundred attempts to find, and a fixed budget stopped such inputs short
// of a minimum the passes could reach (9, 14 and 7 ops where 4 suffice,
// on a bank-account machine).
const (
	choiceBudget      = 600
	choiceMaxAttempts = 20 * choiceBudget
)

// A choiceShrinker shrinks a failing input by editing the choices it
// decodes to rather than its bytes. Each edit rewrites one choice, or
// deletes the bytes of a span or a run of choices, and is kept only if the
// result still fails the same way and is smaller in shortlex order on the
// decoded choices (see shrinkKey).
//
// The passes adapt ideas from Hypothesis's shrinker
// (hypothesis/src/hypothesis/internal/conjecture/shrinker.py, read at
// b187b52): value minimization is its minimize_individual_choices, whose
// lowering of a size choice followed by deletion of a span after it is
// the reverse of the count-lowering here in deleteSpans; lowering equal
// values together is its minimize_duplicated_choices; the adjacent swap
// is a narrow form of its reorder_spans, which also sorts; and the pair
// pass is its redistribute_numeric_pairs. No code is shared. The encoding
// is fuzztape's own, which is what lets an edited choice be written back
// to bytes (see encodeChoice).
type choiceShrinker struct {
	data []byte
	log  *choiceLog
	key  shrinkKey

	keep func([]byte) // if non-nil, called for each new best input

	// run executes d with a choice log attached and reports whether it
	// fails the way the original input did.
	run      func(d []byte) (*choiceLog, bool)
	attempts int
	budget   int
	// renew, when positive, is how many attempts each smaller input
	// found allows after it, up to limit attempts in all.
	renew, limit int
	// late, if non-nil, reports that the shrink is near its deadline,
	// where shrink runs only deleteSpans.
	late func() bool
}

// A shrinkKey orders inputs for shrinking: fewer choices first, then the
// decoded values compared in order, then fewer bytes, then the bytes. It
// is a total order, so a sequence of accepted edits ends, and ordering by
// values rather than bytes is what makes 1000 smaller than 2^20, whose
// IntN encoding is eight bytes shorter.
type shrinkKey struct {
	values []uint64
	data   []byte
}

func keyOf(log *choiceLog, data []byte) shrinkKey {
	v := make([]uint64, len(log.choices))
	for i, c := range log.choices {
		v[i] = c.value
	}
	return shrinkKey{values: v, data: data}
}

func (a shrinkKey) less(b shrinkKey) bool {
	if c := cmp.Compare(len(a.values), len(b.values)); c != 0 {
		return c < 0
	}
	if c := slices.Compare(a.values, b.values); c != 0 {
		return c < 0
	}
	if c := cmp.Compare(len(a.data), len(b.data)); c != 0 {
		return c < 0
	}
	return bytes.Compare(a.data, b.data) < 0
}

// newChoiceShrinker returns a shrinker for data, which must fail. It costs
// one attempt, to record data's choices.
func newChoiceShrinker(data []byte, budget int, run func([]byte) (*choiceLog, bool)) (*choiceShrinker, bool) {
	s := &choiceShrinker{data: data, run: run, budget: budget}
	s.attempts++
	log, ok := run(data)
	if !ok {
		return nil, false
	}
	s.log, s.key = log, keyOf(log, data)
	return s, true
}

// try runs d and keeps it if it fails the same way and is smaller.
func (s *choiceShrinker) try(d []byte) bool {
	if s.attempts >= s.budget {
		return false
	}
	s.attempts++
	log, ok := s.run(d)
	if !ok {
		return false
	}
	k := keyOf(log, d)
	if !k.less(s.key) {
		return false
	}
	s.accept(d, log, k)
	return true
}

// accept makes d, which decodes as log to key k, the smallest input
// found, and renews the attempt budget.
func (s *choiceShrinker) accept(d []byte, log *choiceLog, k shrinkKey) {
	s.data, s.log, s.key = d, log, k
	notifyAccepted(s.keep, d)
	if s.renew > 0 {
		s.budget = max(s.budget, min(s.attempts+s.renew, s.limit))
	}
}

// tryShorter runs d and keeps it only if it fails the same way and decodes
// to strictly fewer choices than s.key. Used by deleteChoices so cutting a
// choice inside a fixed-arity draw cannot merely zero-fill a payload before
// minimizeChoices lowers its selector.
func (s *choiceShrinker) tryShorter(d []byte) bool {
	if s.attempts >= s.budget {
		return false
	}
	s.attempts++
	log, ok := s.run(d)
	if !ok || len(log.choices) >= len(s.key.values) {
		return false
	}
	s.accept(d, log, keyOf(log, d))
	return true
}

func (s *choiceShrinker) spent() bool { return s.attempts >= s.budget }

// shrink runs the passes until a round improves nothing or the budget is
// spent, and returns the smallest failing input found. Once s.late
// reports the deadline near, it spends the remaining attempts on
// deleteSpans. The deadline may interrupt a pass.
func (s *choiceShrinker) shrink() []byte {
	passes := []func(){
		s.trim,
		s.deleteSpans,
		s.deleteChoices,
		s.minimizeChoices,
		s.minimizeDuplicates,
		s.minimizeBytes,
		s.swapSpans,
		s.redistribute,
		s.shiftRuns,
		s.shiftSameBound,
		s.shiftPairs,
		s.shiftSuffixes,
	}
	for !s.spent() {
		before := s.key
		for _, pass := range passes {
			if s.isLate() {
				s.deleteOnly()
				return s.data
			}
			pass()
		}
		if !s.key.less(before) {
			s.deleteAndAdjust()
			if !s.key.less(before) {
				break
			}
		}
	}
	return s.data
}

func (s *choiceShrinker) isLate() bool { return s.late != nil && s.late() }

// deleteOnly runs deleteSpans until it deletes nothing.
func (s *choiceShrinker) deleteOnly() {
	for !s.spent() {
		before := s.key
		s.deleteSpans()
		if !s.key.less(before) {
			return
		}
	}
}

// end returns the offset just past the bytes choices [i, j) consumed.
func (s *choiceShrinker) end(j int) int {
	c := s.log.choices[j-1]
	return c.off + c.n
}

// trim drops input the decoding never read, and rewrites every choice in
// its shortest encoding, which decodes to the same values.
func (s *choiceShrinker) trim() {
	if len(s.log.choices) == 0 {
		s.try(nil)
		return
	}
	d := s.data[:s.end(len(s.log.choices))]
	var out []byte
	for _, c := range s.log.choices {
		enc, ok := s.encode(d, c, c.value)
		if !ok {
			out = append(out, d[c.off:c.off+c.n]...)
			continue
		}
		out = append(out, enc...)
	}
	if !s.try(out) && len(d) < len(s.data) {
		s.try(d)
	}
}

// encode returns the bytes for c set to v, keeping the leading contents of
// a bytes choice. It reports false for a choice with no bytes in the input,
// which past the end of the input is already zero and minimal.
func (s *choiceShrinker) encode(d []byte, c choice, v uint64) ([]byte, bool) {
	if c.n == 0 {
		return nil, false
	}
	enc, ok := encodeChoice(c, v)
	if !ok {
		return nil, false
	}
	if c.kind == bytesChoice || c.kind == rawBytesChoice {
		start, end := content(d, c)
		copy(enc[len(enc)-int(v):], d[start:end])
	}
	return enc, true
}

// content returns the range of the input holding the contents of bytes
// or rawBytes choice c.
func content(d []byte, c choice) (start, end int) {
	if c.kind == rawBytesChoice {
		return c.off, c.off + c.n
	}
	h := 1
	if c.n > 0 && d[c.off] >= 4 {
		h = 9
	}
	return min(c.off+h, c.off+c.n), c.off + c.n
}

// with returns the input with choice i set to v.
func (s *choiceShrinker) with(i int, v uint64) ([]byte, bool) {
	c := s.log.choices[i]
	enc, ok := s.encode(s.data, c, v)
	if !ok {
		return nil, false
	}
	return slices.Concat(s.data[:c.off], enc, s.data[c.off+c.n:]), true
}

// cut returns the input without the bytes of choices [i, j).
func (s *choiceShrinker) cut(i, j int) []byte {
	return slices.Concat(s.data[:s.log.choices[i].off], s.data[s.end(j):])
}

// parent returns the index of the span enclosing span k one level up, or -1.
func (s *choiceShrinker) parent(k int) int {
	sp := s.log.spans[k]
	for p := k - 1; p >= 0; p-- {
		q := s.log.spans[p]
		if q.depth == sp.depth-1 && q.start <= sp.start && sp.end <= q.end {
			return p
		}
	}
	return -1
}

// deleteSpans deletes whole spans — ops, slice elements, generator draws —
// last to first. A span inside a collection is usually counted by the
// collection's first choice, its length, so if the plain deletion does not
// hold the pass also tries it with that count lowered by one: otherwise the
// collection reads the next element's bytes as the deleted one.
func (s *choiceShrinker) deleteSpans() {
	for k := len(s.log.spans) - 1; k >= 0 && !s.spent(); k-- {
		if k >= len(s.log.spans) {
			continue
		}
		sp := s.log.spans[k]
		if sp.end <= sp.start || sp.end > len(s.log.choices) {
			continue
		}
		if s.try(s.cut(sp.start, sp.end)) {
			continue
		}
		p := s.parent(k)
		if p < 0 {
			continue
		}
		lc := s.log.spans[p].start
		c := s.log.choices[lc]
		if lc >= sp.start || c.value == 0 || c.kind != intNChoice {
			continue
		}
		enc, ok := s.encode(s.data, c, c.value-1)
		if !ok {
			continue
		}
		s.try(slices.Concat(s.data[:c.off], enc, s.data[c.off+c.n:s.log.choices[sp.start].off], s.data[s.end(sp.end):]))
	}
}

// deleteAndAdjust deletes one span — an op, a slice element, a
// generator's draws — or, when the log has no spans, one choice, and changes what remains so that it
// still fails, keeping the edit only if it strictly reduces the choice
// count. This escapes local minima where deleting an op alone breaks the
// failure and changing a remaining op restores it. It makes four sweeps,
// each over every deletion, last to first, and stops at the first edit it
// keeps, so that the cheaper passes run again:
//
//  1. raise one integer choice within adjustWindow of the deletion to its
//     maximum, which minimizeChoices then lowers: Add(1)×3 shrinks to
//     Add(1), Add(2) by raising a selector, and four deposits whose sum
//     must reach 50 lose one when another is raised;
//  2. move one such choice by one either way: create, create, delete(2),
//     create loses the first create when the delete's argument becomes 1;
//  3. lower two choices within 2*adjustWindow after the deletion by one,
//     as deleting the op that created an account renumbers both accounts
//     a later transfer names: create(0) create(1) transfer(1, 2, 1)
//     shrinks to create(1) transfer(0, 1, 1);
//  4. write the deleted op's bytes over a sibling op (see moveSpans).
//
// It runs only after the cheaper passes reach a fixed point.
func (s *choiceShrinker) deleteAndAdjust() {
	if len(s.log.choices) < 2 {
		return
	}
	var dels [][2]int
	for k := len(s.log.spans) - 1; k >= 0; k-- {
		sp := s.log.spans[k]
		r := [2]int{sp.start, sp.end}
		if sp.end > sp.start && !slices.Contains(dels, r) {
			dels = append(dels, r)
		}
	}
	if len(s.log.spans) <= 1 && len(s.log.choices) <= 16 {
		for i := len(s.log.choices) - 1; i >= 0; i-- {
			dels = append(dels, [2]int{i, i + 1})
		}
	}
	for _, sweep := range []func(i, j int) bool{
		func(i, j int) bool {
			return s.deleteAdjusting(i, j, func(c choice) []uint64 { return []uint64{c.bound - 1} })
		},
		func(i, j int) bool {
			return s.deleteAdjusting(i, j, func(c choice) []uint64 {
				if c.value == 0 {
					return []uint64{1}
				}
				return []uint64{c.value + 1, c.value - 1}
			})
		},
		s.deleteLoweringPair,
	} {
		for _, r := range dels {
			if s.spent() {
				return
			}
			if sweep(r[0], r[1]) {
				return
			}
		}
	}
	s.moveSpans()
}

// adjustWindow is how many choices either side of a deleted span
// deleteAndAdjust considers changing.
const adjustWindow = 4

// deleteAdjusting tries deleting choices [i, j) with one integer choice
// near them set to each of the values values returns for it. It reports
// whether it kept such an edit.
func (s *choiceShrinker) deleteAdjusting(i, j int, values func(choice) []uint64) bool {
	if j <= i || j > len(s.log.choices) || i == 0 && j == len(s.log.choices) {
		return false
	}
	delOff, delEnd := s.log.choices[i].off, s.end(j)
	for dist := 1; dist <= adjustWindow; dist++ {
		for _, at := range [2]int{i - dist, j - 1 + dist} {
			if at < 0 || at >= len(s.log.choices) {
				continue
			}
			c := s.log.choices[at]
			if c.kind != intNChoice || c.n == 0 {
				continue
			}
			for _, v := range values(c) {
				if v == c.value || v >= c.bound || s.spent() {
					continue
				}
				enc, ok := s.encode(s.data, c, v)
				if !ok {
					continue
				}
				var d []byte
				if at < i {
					d = slices.Concat(s.data[:c.off], enc, s.data[c.off+c.n:delOff], s.data[delEnd:])
				} else {
					d = slices.Concat(s.data[:delOff], s.data[delEnd:c.off], enc, s.data[c.off+c.n:])
				}
				if s.tryShorter(d) {
					return true
				}
			}
		}
	}
	return false
}

// deleteLoweringPair tries deleting choices [i, j) with two of the
// nonzero integer choices among the 2*adjustWindow after them each
// lowered by one. It reports whether it kept such an edit.
func (s *choiceShrinker) deleteLoweringPair(i, j int) bool {
	if j <= i || j >= len(s.log.choices) || i == 0 && j == len(s.log.choices) {
		return false
	}
	var near []int
	for at := j; at < min(j+2*adjustWindow, len(s.log.choices)); at++ {
		if c := s.log.choices[at]; c.kind == intNChoice && c.n > 0 && c.value > 0 {
			near = append(near, at)
		}
	}
	delOff, delEnd := s.log.choices[i].off, s.end(j)
	for x, a := range near {
		for _, b := range near[x+1:] {
			if s.spent() {
				return false
			}
			ca, cb := s.log.choices[a], s.log.choices[b]
			ea, ok := s.encode(s.data, ca, ca.value-1)
			if !ok {
				continue
			}
			eb, ok := s.encode(s.data, cb, cb.value-1)
			if !ok {
				continue
			}
			d := slices.Concat(s.data[:delOff], s.data[delEnd:ca.off], ea, s.data[ca.off+ca.n:cb.off], eb, s.data[cb.off+cb.n:])
			if s.tryShorter(d) {
				return true
			}
		}
	}
	return false
}

// moveSpans deletes one span and writes its bytes over a sibling span
// near it, keeping the edit only if it strictly reduces the choice
// count: it moves an op to where another was. This is the last sweep
// of deleteAndAdjust. In put(0) put(1) pin(0) put(0) get(1) put(2)
// put(3), which fails once three other keys evict the pinned 0, neither
// put(1) nor get(1) can go alone, but put(1) can replace get(1).
func (s *choiceShrinker) moveSpans() {
	for k := len(s.log.spans) - 1; k >= 0 && !s.spent(); k-- {
		a := s.log.spans[k]
		if a.end <= a.start || a.end > len(s.log.choices) {
			continue
		}
		n := 0
		for dist := 1; n < 2*adjustWindow && (k-dist >= 0 || k+dist < len(s.log.spans)); dist++ {
			for _, m := range [2]int{k - dist, k + dist} {
				if m < 0 || m >= len(s.log.spans) || s.spent() {
					continue
				}
				b := s.log.spans[m]
				if b.depth != a.depth || b.end <= b.start || b.end > len(s.log.choices) || b.start < a.end && a.start < b.end {
					continue
				}
				n++
				ab := s.spanBytes(a)
				if ab == nil {
					continue
				}
				aOff, aEnd := s.log.choices[a.start].off, s.end(a.end)
				bOff, bEnd := s.log.choices[b.start].off, s.end(b.end)
				var d []byte
				if b.start < a.start {
					d = slices.Concat(s.data[:bOff], ab, s.data[bEnd:aOff], s.data[aEnd:])
				} else {
					d = slices.Concat(s.data[:aOff], s.data[aEnd:bOff], ab, s.data[bEnd:])
				}
				if s.tryShorter(d) {
					return
				}
			}
		}
	}
}

// deleteChoices deletes contiguous ranges of choices that are not enclosed in
// explicit spans (for example, recursive trees or manually looped draws). It
// tries disjoint blocks of halving size, short prefix cuts after the first
// choice (promoting a right subtree past an op selector), and small sliding
// cuts of size 3, 2, and 1.
func (s *choiceShrinker) deleteChoices() {
	if len(s.log.choices) <= 2 {
		return
	}
	// Disjoint block deletion (halving block size down to 4).
	for k := len(s.log.choices) / 2; k >= 4 && !s.spent(); k /= 2 {
		for i := len(s.log.choices) - k; i >= 0 && !s.spent(); i -= k {
			if i+k <= len(s.log.choices) {
				s.tryShorter(s.cut(i, i+k))
			}
		}
	}
	// Prefix cuts after choice 0 (e.g. op selector) for widths 8 down to 4,
	// promoting a right subtree to the root in one step.
	if len(s.log.choices) <= 32 {
		for k := min(8, len(s.log.choices)-2); k >= 4 && !s.spent(); k-- {
			if 1+k <= len(s.log.choices) {
				s.tryShorter(s.cut(1, 1+k))
			}
		}
	}
	// Sliding small-window deletion: k = 3, 2 (for compact logs), then k = 1.
	maxK := 1
	if len(s.log.choices) <= 24 {
		maxK = 3
	}
	for k := maxK; k >= 1 && !s.spent(); k-- {
		for i := len(s.log.choices) - k; i >= 0 && !s.spent(); i-- {
			if i+k > len(s.log.choices) {
				continue
			}
			if i == 0 && k == 1 && s.log.choices[0].bound == 1 {
				continue
			}
			s.tryShorter(s.cut(i, i+k))
		}
	}
}

// minimizeChoices lowers each choice to the smallest value that still
// fails: zero first, then a binary search between the largest value known
// to pass and the smallest known to fail. The search assumes failure is
// monotone in the value, which it often is not; it still only ever keeps a
// value that fails.
func (s *choiceShrinker) minimizeChoices() {
	for i := 0; i < len(s.log.choices) && !s.spent(); i++ {
		s.minimize(i)
	}
}

func (s *choiceShrinker) minimize(i int) {
	c := s.log.choices[i]
	if c.n == 0 || c.value == 0 {
		return
	}
	if d, ok := s.with(i, 0); ok && s.try(d) {
		return
	}
	lo, hi := uint64(0), c.value
	for hi-lo > 1 && !s.spent() && i < len(s.log.choices) {
		mid := lo + (hi-lo)/2
		d, ok := s.with(i, mid)
		if ok && s.try(d) {
			hi = mid
		} else {
			lo = mid
		}
	}
	// If binary search stalled above 2 on a non-monotonic predicate, probe
	// small values 1..min(8, hi-2) (0 and hi-1 were already tested) and stop
	// on the first failure.
	const smallProbeMax = 8
	for v := uint64(1); v+1 < hi && v <= smallProbeMax && !s.spent() && i < len(s.log.choices); v++ {
		if d, ok := s.with(i, v); ok && s.try(d) {
			return
		}
	}
}

// minimizeBytes lowers each content byte of a bytes choice, zero first and
// then by binary search, as minimizeChoices does for whole values.
func (s *choiceShrinker) minimizeBytes() {
	for i := 0; i < len(s.log.choices) && !s.spent(); i++ {
		c := s.log.choices[i]
		if c.kind != bytesChoice && c.kind != rawBytesChoice {
			continue
		}
		s.deleteContent(i)
		if i >= len(s.log.choices) || (s.log.choices[i].kind != bytesChoice && s.log.choices[i].kind != rawBytesChoice) {
			continue
		}
		c = s.log.choices[i]
		start, end := content(s.data, c)
		for p := start; p < end && !s.spent(); p++ {
			b := s.data[p]
			if b == 0 {
				continue
			}
			set := func(v byte) []byte {
				d := slices.Clone(s.data)
				d[p] = v
				return d
			}
			if s.try(set(0)) {
				continue
			}
			lo, hi := byte(0), b
			for hi-lo > 1 && !s.spent() {
				mid := lo + (hi-lo)/2
				if s.try(set(mid)) {
					hi = mid
				} else {
					lo = mid
				}
			}
		}
	}
}

// swapSpans exchanges adjacent sibling spans with the same label, which
// sorts a run of like ops or elements toward their smallest order.
func (s *choiceShrinker) swapSpans() {
	for k := 0; k+1 < len(s.log.spans) && !s.spent(); k++ {
		a := s.log.spans[k]
		for m := k + 1; m < len(s.log.spans); m++ {
			b := s.log.spans[m]
			if b.start < a.end {
				continue
			}
			if b.start == a.end && b.depth == a.depth && b.label == a.label && a.end > a.start && b.end > b.start {
				ao := s.log.choices[a.start].off
				s.try(slices.Concat(s.data[:ao], s.spanBytes(b), s.spanBytes(a), s.data[s.end(b.end):]))
			}
			break
		}
	}
}

// spanBytes returns the encoding of span sp's choices, written out in full
// where the input ran out: a span moved away from the end of the input
// would otherwise read its missing bytes from whatever follows it.
func (s *choiceShrinker) spanBytes(sp span) []byte {
	var out []byte
	for _, c := range s.log.choices[sp.start:sp.end] {
		if !c.over {
			out = append(out, s.data[c.off:c.off+c.n]...)
			continue
		}
		enc, ok := encodeChoice(c, c.value)
		if !ok {
			return nil
		}
		if (c.kind == bytesChoice || c.kind == rawBytesChoice) && c.n > 0 {
			start, end := content(s.data, c)
			copy(enc[len(enc)-int(c.value):], s.data[start:end])
		}
		out = append(out, enc...)
	}
	return out
}

// redistribute moves value from an earlier integer choice to a later one
// within a short window: lowering the first by d and raising the second by
// d keeps a sum constraint satisfied while making the sequence smaller,
// which minimizing each value alone cannot do. It keeps the largest d that
// fails, by binary search after confirming a 1-step move works.
func (s *choiceShrinker) redistribute() {
	const window = 8
	for i := 0; i < len(s.log.choices) && !s.spent(); i++ {
		for j := i + 1; j < min(i+window, len(s.log.choices)) && !s.spent(); j++ {
			if i >= len(s.log.choices) || j >= len(s.log.choices) {
				return
			}
			a, b := s.log.choices[i], s.log.choices[j]
			if a.kind != intNChoice || b.kind != intNChoice || a.value == 0 || a.n == 0 || b.n == 0 {
				continue
			}
			if b.value+1 >= b.bound {
				continue
			}
			maxMove := min(a.value, b.bound-1-b.value)
			move := func(d uint64) bool {
				if d == 0 || d > a.value || b.value+d >= b.bound {
					return false
				}
				eb, ok := s.encode(s.data, b, b.value+d)
				if !ok {
					return false
				}
				ea, ok := s.encode(s.data, a, a.value-d)
				if !ok {
					return false
				}
				return s.try(slices.Concat(s.data[:a.off], ea, s.data[a.off+a.n:b.off], eb, s.data[b.off+b.n:]))
			}
			if move(maxMove) {
				continue
			}
			if maxMove == 1 || !move(1) {
				continue
			}
			if j >= len(s.log.choices) {
				return
			}
			a, b = s.log.choices[i], s.log.choices[j]
			if a.kind != intNChoice || b.kind != intNChoice {
				continue
			}
			lo, hi := uint64(0), maxMove-1 // additional amount moved so far, and above it
			for hi-lo > 1 && !s.spent() {
				mid := lo + (hi-lo)/2
				if move(mid - lo) {
					// The choices moved by mid-lo; rebase the search on
					// them, unless the move changed what decodes there.
					if j >= len(s.log.choices) {
						return
					}
					a, b = s.log.choices[i], s.log.choices[j]
					if a.kind != intNChoice || b.kind != intNChoice {
						break
					}
					lo = mid
				} else {
					hi = mid
				}
			}
		}
	}
}

// shiftRuns lowers maximal contiguous runs of k >= 2 integer choices of the
// same bound by a shared delta, collapsing coupled constraints (such as
// ordered windows a < b < c with c - a <= 30) that single-choice shrinking
// and pair redistribution cannot move.
func (s *choiceShrinker) shiftRuns() {
	for i := 0; i < len(s.log.choices) && !s.spent(); {
		c := s.log.choices[i]
		if c.kind != intNChoice || c.n == 0 || c.value == 0 {
			i++
			continue
		}
		j := i + 1
		for j < len(s.log.choices) {
			cj := s.log.choices[j]
			if cj.kind != intNChoice || cj.bound != c.bound || cj.n == 0 || cj.value == 0 {
				break
			}
			j++
		}
		if j-i < 2 {
			i = j
			continue
		}
		s.shiftWindow(i, j)
		i = j
	}
}

func (s *choiceShrinker) shiftWindow(start, end int) {
	if end > len(s.log.choices) || end-start < 2 {
		return
	}
	minVal := s.log.choices[start].value
	for k := start + 1; k < end; k++ {
		minVal = min(minVal, s.log.choices[k].value)
	}
	if minVal == 0 {
		return
	}
	shift := func(delta uint64) bool {
		if delta == 0 || end > len(s.log.choices) {
			return false
		}
		d := s.data
		for k := end - 1; k >= start; k-- {
			ck := s.log.choices[k]
			if ck.n == 0 || ck.value < delta {
				return false
			}
			enc, ok := s.encode(d, ck, ck.value-delta)
			if !ok {
				return false
			}
			d = slices.Concat(d[:ck.off], enc, d[ck.off+ck.n:])
		}
		return s.try(d)
	}
	if shift(minVal) {
		return
	}
	if !shift(1) {
		return
	}
	// Delta=1 succeeded; binary search the remaining [0, minVal-1] shift.
	lo, hi := uint64(0), minVal-1
	for hi-lo > 1 && !s.spent() {
		mid := lo + (hi-lo)/2
		if shift(mid - lo) {
			lo = mid
		} else {
			hi = mid
		}
	}
}

// shiftIndices lowers a sorted set of k >= 2 non-zero integer choices by a
// shared delta, trying the full minVal first, then 1 (bailing if 1 fails),
// then binary searching the remaining range.
func (s *choiceShrinker) shiftIndices(idxs []int) {
	if len(idxs) < 2 {
		return
	}
	minVal := uint64(0)
	for n, idx := range idxs {
		if idx >= len(s.log.choices) {
			return
		}
		ck := s.log.choices[idx]
		if ck.kind != intNChoice || ck.n == 0 || ck.value == 0 {
			return
		}
		if n == 0 || ck.value < minVal {
			minVal = ck.value
		}
	}
	if minVal == 0 {
		return
	}
	shift := func(delta uint64) bool {
		if delta == 0 {
			return false
		}
		d := s.data
		for k := len(idxs) - 1; k >= 0; k-- {
			idx := idxs[k]
			if idx >= len(s.log.choices) {
				return false
			}
			ck := s.log.choices[idx]
			if ck.kind != intNChoice || ck.n == 0 || ck.value < delta {
				return false
			}
			enc, ok := s.encode(d, ck, ck.value-delta)
			if !ok {
				return false
			}
			d = slices.Concat(d[:ck.off], enc, d[ck.off+ck.n:])
		}
		return s.try(d)
	}
	if shift(minVal) {
		return
	}
	if minVal == 1 || !shift(1) {
		return
	}
	lo, hi := uint64(0), minVal-1
	for hi-lo > 1 && !s.spent() {
		mid := lo + (hi-lo)/2
		if shift(mid - lo) {
			lo = mid
		} else {
			hi = mid
		}
	}
}

// shiftSameBound lowers non-contiguous groups of k >= 2 non-zero integer
// choices that share a bound (such as interleaved struct fields in a slice)
// by a shared delta.
func (s *choiceShrinker) shiftSameBound() {
	groups := map[uint64][]int{}
	var bounds []uint64
	for i, c := range s.log.choices {
		if c.kind != intNChoice || c.n == 0 || c.value == 0 {
			continue
		}
		if _, ok := groups[c.bound]; !ok {
			bounds = append(bounds, c.bound)
		}
		groups[c.bound] = append(groups[c.bound], i)
	}
	for _, b := range bounds {
		if s.spent() {
			return
		}
		idxs := groups[b]
		if len(idxs) < 2 || idxs[len(idxs)-1]-idxs[0]+1 == len(idxs) {
			continue
		}
		s.shiftIndices(idxs)
	}
}

// shiftPairs lowers pairs (i, j) of non-zero integer choices within a short
// window by a shared delta, collapsing coupled difference or balance
// constraints (such as interval length + next start, or debit/credit legs)
// even across different bounds.
func (s *choiceShrinker) shiftPairs() {
	const window = 8
	var pair [2]int
	for i := 0; i < len(s.log.choices) && !s.spent(); i++ {
		a := s.log.choices[i]
		if a.kind != intNChoice || a.n == 0 || a.value == 0 {
			continue
		}
		for j := i + 1; j < min(i+window, len(s.log.choices)) && !s.spent(); j++ {
			if i >= len(s.log.choices) || j >= len(s.log.choices) {
				return
			}
			a = s.log.choices[i]
			b := s.log.choices[j]
			if a.kind != intNChoice || a.n == 0 || a.value == 0 {
				break
			}
			if b.kind != intNChoice || b.n == 0 || b.value == 0 {
				continue
			}
			pair[0], pair[1] = i, j
			s.shiftIndices(pair[:])
		}
	}
}

// shiftSuffixes lowers suffixes of k >= 3 non-zero integer choices spanning
// multiple bounds by a shared delta, collapsing multi-variable coupled chains
// (such as an interval length coupled to all later starts, or proportional
// tuples with mixed bounds) that same-bound and pair shifts cannot move.
func (s *choiceShrinker) shiftSuffixes() {
	const maxStarts = 16
	var nz []int
	for i, c := range s.log.choices {
		if c.kind == intNChoice && c.n > 0 && c.value > 0 {
			nz = append(nz, i)
		}
	}
	for k := 0; k+2 < len(nz) && k < maxStarts && !s.spent(); k++ {
		suf := nz[k:]
		if suf[0] >= len(s.log.choices) {
			return
		}
		b0 := s.log.choices[suf[0]].bound
		mixed := false
		for _, idx := range suf[1:] {
			if idx < len(s.log.choices) && s.log.choices[idx].bound != b0 {
				mixed = true
				break
			}
		}
		if !mixed {
			continue
		}
		s.shiftIndices(suf)
	}
}

// deleteContent deletes single content bytes of bytes choice i, last to
// first, shortening its length to match.
func (s *choiceShrinker) deleteContent(i int) {
	for k := int(s.log.choices[i].value) - 1; k >= 0 && !s.spent(); k-- {
		if i >= len(s.log.choices) {
			return
		}
		c := s.log.choices[i]
		if (c.kind != bytesChoice && c.kind != rawBytesChoice) || k >= int(c.value) {
			return
		}
		start, end := content(s.data, c)
		if start+k >= end {
			continue
		}
		enc, ok := encodeChoice(c, c.value-1)
		if !ok {
			return
		}
		rest := slices.Concat(s.data[start:start+k], s.data[start+k+1:end])
		copy(enc[len(enc)-int(c.value-1):], rest)
		s.try(slices.Concat(s.data[:c.off], enc, s.data[c.off+c.n:]))
	}
}

// minimizeDuplicates lowers every choice holding the same value together,
// for each value two or more choices of one kind and bound share. Equal
// values are often equal because the failure needs them to be — a key
// written and then read — and lowering either alone breaks the failure.
// It adapts Hypothesis's minimize_duplicated_choices.
func (s *choiceShrinker) minimizeDuplicates() {
	type group struct {
		kind  choiceKind
		bound uint64
		value uint64
	}
	seen := map[group]int{}
	var order []group
	for _, c := range s.log.choices {
		if c.n == 0 || c.value == 0 {
			continue
		}
		g := group{c.kind, c.bound, c.value}
		if seen[g]++; seen[g] == 2 {
			order = append(order, g)
		}
	}
	for _, g := range order {
		set := func(v uint64) bool {
			d := s.data
			ok := false
			for i := len(s.log.choices) - 1; i >= 0; i-- {
				c := s.log.choices[i]
				if c.n == 0 || c.kind != g.kind || c.bound != g.bound || c.value != g.value {
					continue
				}
				enc, encOK := s.encode(d, c, v)
				if !encOK {
					return false
				}
				d = slices.Concat(d[:c.off], enc, d[c.off+c.n:])
				ok = true
			}
			return ok && s.try(d)
		}
		if s.spent() || set(0) {
			continue
		}
		lo, hi := uint64(0), g.value
		for hi-lo > 1 && !s.spent() {
			mid := lo + (hi-lo)/2
			if set(mid) {
				hi, g.value = mid, mid
			} else {
				lo = mid
			}
		}
	}
}
