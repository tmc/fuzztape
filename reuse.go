package fuzztape

import "math/rand"

// A valueReuse makes a fresh random case repeat values it has already
// drawn, which is what a failure needing two ops to agree on a value
// requires and random bytes almost never supply. Like a genBias it
// rewrites the input in place, before the bytes decode, so the case is
// an ordinary input that replays and shrinks as any other.
//
// It stands in for span mutants (see spliceSpans) on machines with no
// T.Target score, which get none: there a span mutant costs a case of
// its own, while a reused value costs nothing.
type valueReuse struct {
	rng   *rand.Rand
	until int // the input offset where the last copy ends
}

// reuseFor returns the value reuse for the input s.next just returned,
// or nil if it gets none: only random inputs of stateful machines that
// make no span mutants get it, and only half of them.
func reuseFor(s *search) *valueReuse {
	if !s.random || s.maxOps <= 1 || s.splicing() || s.reuse.Intn(2) == 0 {
		return nil
	}
	return &valueReuse{rng: s.reuse}
}

// copying reports whether t is reading bytes the last copy wrote, which
// nothing else should rewrite.
func (r *valueReuse) copying(t *Tape) bool { return t.pos < r.until }

// copyAt writes data[src] at t's position, if it fits, and reports
// whether it did.
func (r *valueReuse) copyAt(t *Tape, src region) bool {
	n := src.end - src.start
	if n <= 0 || t.over || t.pos+n > len(t.data) || src.end > t.pos {
		return false
	}
	copy(t.data[t.pos:], t.data[src.start:src.end])
	r.until = t.pos + n
	return true
}

// op, called as an op named name starts, after its selector, copies
// over its arguments, one time in four, the arguments of an earlier op
// in the case: half the time one of the same name, which then repeats
// those values, and otherwise any.
func (r *valueReuse) op(t *Tape, name string) {
	if r.copying(t) || r.rng.Intn(4) != 0 {
		return
	}
	l := t.log
	same := r.rng.Intn(2) == 0
	n := 0
	for k, s := range l.spans {
		if s.depth != 0 || k == 0 && s.label == "Init" || s.end <= s.start+1 || s.end > len(l.choices) {
			continue
		}
		if same && s.label != name {
			continue
		}
		if l.choices[s.end-1].over {
			continue
		}
		n++
	}
	if n == 0 {
		return
	}
	pick := r.rng.Intn(n)
	for k, s := range l.spans {
		if s.depth != 0 || k == 0 && s.label == "Init" || s.end <= s.start+1 || s.end > len(l.choices) {
			continue
		}
		if same && s.label != name {
			continue
		}
		first, last := l.choices[s.start+1], l.choices[s.end-1]
		if last.over {
			continue
		}
		if pick == 0 {
			r.copyAt(t, region{first.off, last.off + last.n})
			return
		}
		pick--
	}
}

// draw, called before a wide draw of kind and bound inside an op,
// copies over it, one time in four, an earlier draw of the same kind
// and bound, which then decodes to the same value.
func (r *valueReuse) draw(t *Tape, kind choiceKind, bound uint64) {
	l := t.log
	if r.copying(t) || len(l.open) == 0 || r.rng.Intn(4) != 0 {
		return
	}
	n := 0
	for _, c := range l.choices {
		if c.kind == kind && c.bound == bound && !c.over {
			n++
		}
	}
	if n == 0 {
		return
	}
	pick := r.rng.Intn(n)
	for _, c := range l.choices {
		if c.kind == kind && c.bound == bound && !c.over {
			if pick == 0 {
				r.copyAt(t, region{c.off, c.off + c.n})
				return
			}
			pick--
		}
	}
}

// copying reports whether t is reading bytes a value reuse copied.
func (l *choiceLog) copying(t *Tape) bool { return l.reuse != nil && l.reuse.copying(t) }
