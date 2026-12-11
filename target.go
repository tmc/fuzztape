package fuzztape

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
)

// Target reports score as an observation of the current input under label,
// guiding [Machine.Run] toward higher scores. It keeps the input that
// scored highest for each label and spends part of its case budget mutating it,
// keeping a mutant whenever it scores at least as well. A test calls Target
// with a quantity that grows as the system nears a failure it cannot reach
// by chance: a queue depth, a retry count, a latency. Labels are
// independent, and "" is an ordinary label.
//
// An input that reports one label more than once is scored by the highest
// value it reported. A NaN score is ignored.
//
// Target changes which inputs Run generates, never how an input decodes, so
// a failing input found this way is shrunk, saved, and replayed like any
// other. Under [Machine.Fuzz] the fuzzing engine chooses inputs and Target
// does not guide it; the highest score seen per label in the process is
// logged when it improves.
//
// This is Hypothesis's targeted property-based testing (hypothesis.target,
// after Löscher and Sagonas, "Targeted property-based testing", ISSTA 2017):
// a hill climb that steps the integers an input decodes to, by powers of
// two, mixed with edits to its bytes.
//
// Like [T.Errorf], Target may be called from any goroutine.
func (t *T) Target(score float64, label string) {
	if math.IsNaN(score) {
		return
	}
	if r, ok := t.report.(interface{ target(string, float64) }); ok {
		r.target(label, score)
	}
}

// target records score under label, keeping the highest per label.
func (e *execution[S]) target(label string, score float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if old, ok := e.result.targets[label]; ok && old >= score {
		return
	}
	if e.result.targets == nil {
		e.result.targets = make(map[string]float64)
	}
	e.result.targets[label] = score
	if e.result.targetOps == nil {
		e.result.targetOps = make(map[string]int)
	}
	e.result.targetOps[label] = e.op
}

// maxMutant bounds the length of an input a mutation produces. Mutation
// grows inputs to reach longer op sequences; without a bound a climb on a
// score that rewards length grows them without limit.
const maxMutant = 4096

// A search generates the inputs [Machine.Run] tries.
//
// Until some input reports a [T.Target] score, every input is drawn from
// cases exactly as Run always has, so a seed names the same inputs it
// did before guidance existed, whatever they decode to.
//
// Once one has, each random input that passes is followed by
// spliceRounds span mutants of it (see spliceSpans), which copy one op or
// drawn value of the input over another of the same name or kind: what a
// failure needing two ops to agree on a value requires, and random bytes
// almost never supply. Splicing is reserved for guided machines because
// it spends cases random inputs would otherwise get. Other machines get
// the same agreement for free, from values a fresh input copies from
// earlier in itself as it is drawn (see valueReuse).
//
// After the first quarter of the budget, three inputs in four are mutants
// of the best input for
// one label, the labels taken in turn; the fourth is generated as above,
// which keeps exploring and can displace a best input on its own. Half
// the guided inputs step one wide integer choice of the input a climb
// has reached (see climb), and the rest, and all of them once the climb
// has nowhere to go, are byte mutants of the best input (see mutate).
//
// Mutation draws from mut, a stream separate from cases, so neither
// splicing nor guidance shifts the random inputs.
type search struct {
	cases  *rand.Rand
	mut    *rand.Rand
	swarm  *rand.Rand
	bias   *rand.Rand
	reuse  *rand.Rand
	iters  int
	n      int
	turn   int
	labels []string // sorted, so the turn order is deterministic
	best   map[string]scored

	// splice is the passed random input span mutants are made from,
	// and splices the number still to make from it.
	splice  scored
	splices int
	random  bool // whether the last input returned was a random one
	guided  bool // whether the guide supplied the last input returned

	// spliceAlways makes span mutants before any input has scored.
	// It is for tests and benchmarks of splicing.
	spliceAlways bool

	// maxOps is the machine's step limit (0 means default 64), and tapeMax
	// is the estimated byte length needed for a random input to reach up to
	// min(maxOps, 64) steps without running out of tape.
	maxOps    int
	tapeMax   int
	randCount int

	// climbs holds the choice-stepping climb on each label's best
	// input, and climbing the climb the last input returned stepped.
	climbs   map[string]*climb
	climbing *climb

	// opMutMask controls which op-level mutation operators are enabled,
	// and opPool holds recent complete op byte-slices for op-level splicing.
	opMutMask opMutKind
	opPool    [][]byte
	opPoolPos int

	// noSwarm disables generation-time swarm op subsetting for this search.
	noSwarm bool

	// noSuffixExt disables suffix-extension mutation for ablation testing.
	noSuffixExt bool

	// guide, when non-nil, offers inputs derived from cases that reached
	// new code; see guide.go. A plain build has none.
	guide *guide
}

type scored struct {
	data   []byte
	log    *choiceLog
	score  float64
	bestOp int // 0-based op index where score last improved, or -1
}

func newSearch(seed int64, iters int) *search {
	return &search{
		cases:     rand.New(rand.NewSource(seed)),
		mut:       rand.New(rand.NewSource(seed ^ 0x5eed7a26e7)),
		swarm:     rand.New(rand.NewSource(seed ^ 0x57a2a11)),
		bias:      rand.New(rand.NewSource(seed ^ 0x61a5b1a5)),
		reuse:     rand.New(rand.NewSource(seed ^ 0x2e05e)),
		iters:     iters,
		maxOps:    64,
		best:      make(map[string]scored),
		climbs:    make(map[string]*climb),
		opMutMask: defaultOpMutMask(),
	}
}

// swarmFor returns a per-case swarm op filter for the input next just
// returned, or nil when all ops should be eligible (non-random inputs,
// stateless machines, single-op machines, or the all-ops share).
//
// The first 4 random cases alternate all ops (1, 3) and a swarm subset
// (2, 4), so a machine with a tiny budget still sees every op early while
// a bug a subset reaches can fail from case 2. After that the swarm share
// is 40%, rising to 60% after 12 random cases.
func swarmFor[S any](s *search, ops []Op[S]) *swarmState {
	if s.noSwarm || !s.random || s.maxOps <= 1 || len(ops) < 2 {
		return nil
	}
	if s.randCount <= 4 {
		if s.randCount%2 != 0 {
			return nil
		}
		return newSwarmState(s.swarm, ops)
	}
	share := 2
	if s.randCount > 12 {
		share = 3
	}
	if s.swarm.Intn(5) >= share {
		return nil
	}
	return newSwarmState(s.swarm, ops)
}

// next returns the next input to try.
func (s *search) next() []byte {
	i := s.n
	s.n++
	s.random = false
	s.guided = false
	s.climbing = nil
	if len(s.labels) > 0 && i >= s.iters/4 && s.mut.Intn(4) != 0 {
		label := s.labels[s.turn%len(s.labels)]
		s.turn++
		b := s.best[label]
		if s.mut.Intn(2) == 0 {
			if d, ok := s.step(label); ok {
				return d
			}
			if b.log != nil {
				if d, ok := mutateChoice(s.mut, b.data, b.log); ok {
					return d
				}
			}
		} else if s.maxOps > 1 && b.log != nil {
			if !s.noSuffixExt && b.bestOp >= 0 && s.mut.Intn(2) == 0 {
				if d, ok := extendSuffix(s.mut, b.data, b.log, b.bestOp); ok {
					return d
				}
			}
			if s.opMutMask != 0 && s.mut.Intn(3) != 0 {
				if d, ok := mutateOpsNear(s.mut, b.data, b.log, s.opPool, s.opMutMask, b.bestOp); ok {
					return d
				}
			}
		}
		return mutate(s.mut, b.data)
	}
	for s.splices > 0 {
		s.splices--
		if d, ok := spliceSpans(s.mut, s.splice.data, s.splice.log); ok {
			return d
		}
		if s.maxOps > 1 && s.opMutMask != 0 && s.randCount%4 == 0 {
			if d, ok := mutateOps(s.mut, s.splice.data, s.splice.log, s.opPool, s.opMutMask); ok {
				return d
			}
		}
	}
	if s.guide != nil {
		if d, ok := s.guide.next(); ok {
			s.guided = true
			return d
		}
	}
	s.random = true
	n := 16 + s.cases.Intn(496)
	// Nine in ten random tapes are long enough to reach MaxOps.
	if s.tapeMax > n && s.randCount%10 != 0 {
		n = min(maxMutant, s.tapeMax)
	}
	s.randCount++
	data := make([]byte, n)
	s.cases.Read(data)
	return data
}

// extendSuffix returns a mutant of data that keeps the exact prefix through
// focusOp (the op that last improved the target score) and replaces the tail
// with fresh random bytes. This lets guided search explore continuations
// from a high-scoring state without corrupting the prefix that reached it.
func extendSuffix(rng *rand.Rand, data []byte, log *choiceLog, focusOp int) ([]byte, bool) {
	if log == nil || focusOp < 0 {
		return nil, false
	}
	ops := opRegions(log, len(data))
	if focusOp >= len(ops) {
		return nil, false
	}
	cut := ops[focusOp].end
	if cut <= 0 || cut > len(data) || cut >= maxMutant {
		return nil, false
	}
	tailLen := min(16+rng.Intn(128), maxMutant-cut)
	out := make([]byte, cut+tailLen)
	copy(out, data[:cut])
	rng.Read(out[cut:])
	return out, true
}

// observe records that data, the input next last returned, passed, with
// log the choices it decoded to and scores the scores it reported. A
// score at least as high as the best for its label replaces it: accepting
// ties lets the climb drift across plateaus, where no single byte edit
// raises the score.
func (s *search) observe(data []byte, log *choiceLog, scores map[string]float64) {
	c := s.climbing
	for label, v := range scores {
		b, ok := s.best[label]
		if !ok {
			i, _ := slices.BinarySearch(s.labels, label)
			s.labels = slices.Insert(s.labels, i, label)
		}
		if !ok || v >= b.score {
			bestData := data
			if log != nil {
				if used := log.consumed(); used > 0 && used < len(bestData) {
					bestData = bestData[:used]
				}
			}
			bestOp := -1
			if log != nil && log.targetOps != nil {
				if op, has := log.targetOps[label]; has {
					bestOp = op
				}
			}
			s.best[label] = scored{data: bestData, log: log.clone(), score: v, bestOp: bestOp}
			if (!ok || v > b.score) && log != nil && s.maxOps > 1 && s.opMutMask&opMutSplice != 0 {
				s.recordOps(bestData, log)
			}
		}
		switch {
		case c != nil && c.label == label:
			c.observe(data, log, v)
			c = nil
		case ok && v > b.score:
			// A better input from elsewhere starts a new climb.
			delete(s.climbs, label)
		}
	}
	if c != nil {
		c.observe(nil, nil, math.Inf(-1))
	}
	if s.random && log != nil && s.maxOps > 1 {
		s.adaptTapeLen(len(data), log)
		if s.opMutMask&opMutSplice != 0 {
			s.recordOps(data, log)
		}
	}
	if s.random && log != nil && s.splicing() {
		// A guided machine splices no span in its first 6 random
		// cases, then after one case in three, or one in two when the
		// input holds a span of several high-entropy choices.
		scheduleSplice := true
		if !s.spliceAlways && s.maxOps > 1 {
			if s.randCount <= 6 {
				scheduleSplice = false
			} else if hasHighEntropySpan(log) {
				scheduleSplice = s.randCount%2 == 0
			} else {
				scheduleSplice = s.randCount%3 == 0
			}
		}
		if scheduleSplice {
			s.splice = scored{data: data, log: log.clone()}
			s.splices = spliceRounds
		}
	}
}

// splicing reports whether passing random inputs are followed by span
// mutants: only once some input has reported a T.Target score. Before,
// fresh inputs reuse their own values instead (see valueReuse).
func (s *search) splicing() bool {
	return s.spliceAlways || s.maxOps > 1 && len(s.labels) > 0
}

// adaptTapeLen estimates how many bytes a random tape needs to reach
// min(s.maxOps, 64) ops, based on the ops and bytes consumed by log.
func (s *search) adaptTapeLen(dataLen int, log *choiceLog) {
	ops := 0
	for k, sp := range log.spans {
		if sp.depth == 0 && !(k == 0 && sp.label == "Init") {
			ops++
		}
	}
	if ops == 0 {
		return
	}
	used := log.consumed()
	if used == 0 {
		return
	}
	targetOps := min(s.maxOps, 64)
	ranOut := used >= dataLen || (len(log.choices) > 0 && log.choices[len(log.choices)-1].over)
	bytesPerOp := (used + ops - 1) / ops
	est := targetOps * bytesPerOp
	need := min(est+est/4+64, maxMutant)
	if ops < targetOps && ranOut || need > s.tapeMax {
		s.tapeMax = max(s.tapeMax, need)
	}
}

// A climb hill-climbs an input for one label by stepping its integer
// choices one at a time, from the last to the first: each is moved by 1,
// 2, 4, and so on while the score improves, and the direction turns
// whenever a step of 1 misses, until steps of 1 miss both ways. A pass
// over the choices that improved anything is followed by another. An
// improvement becomes the input climbed from, and, through observe, the
// label's best. Stepping a decoded value and re-encoding it reaches
// values that byte edits, which break the tape's variable-length
// encodings, rarely do.
//
// A climb keeps its own input rather than following the label's best,
// which other inputs replace on a tie: an input with other choices at
// other offsets, where the climb's place means nothing.
//
// This is Hypothesis's and Hegel's target optimizer (libhegel
// targeting.rs, hill_climb), with the exponential probe restarted from 1
// after each miss in place of a binary search.
type climb struct {
	label     string
	cur       scored       // the input climbed from
	selectors map[int]bool // choice indices that select ops (never climbed)
	i         int          // index in cur of the choice being stepped
	down      bool         // stepping down rather than up
	step      uint64       // size of the next step
	misses    int          // consecutive misses of a step of 1 at choice i
	gained    bool         // whether this pass over the choices improved the score
}

// opSelectors returns the choice indices that select ops: the first choice
// of each top-level non-Init span (matching spans.go).
func opSelectors(log *choiceLog) map[int]bool {
	if log == nil {
		return nil
	}
	sel := make(map[int]bool)
	for k, sp := range log.spans {
		if k == 0 && sp.label == "Init" || sp.start >= sp.end || sp.end > len(log.choices) {
			continue
		}
		if sp.depth == 0 {
			sel[sp.start] = true
		}
	}
	return sel
}

// step returns the input label's climb tries next, or false if the climb
// has stepped every choice without gain. A climb starts from the label's
// best input, and starts again when observe sees a better one.
func (s *search) step(label string) ([]byte, bool) {
	c := s.climbs[label]
	if c == nil {
		b := s.best[label]
		if b.log == nil {
			return nil, false
		}
		c = &climb{
			label:     label,
			cur:       b,
			selectors: opSelectors(b.log),
			i:         len(b.log.choices) - 1,
			step:      1,
		}
		s.climbs[label] = c
	}
	if c.i < 0 && c.gained {
		c.i, c.gained = len(c.cur.log.choices)-1, false
	}
	for ; c.i >= 0; c.next() {
		if c.selectors[c.i] {
			continue
		}
		ch := c.cur.log.choices[c.i]
		for range 2 {
			v, ok := stepped(ch, c.down, c.step)
			if !ok {
				c.miss()
				continue
			}
			enc, ok := encodeChoice(ch, v)
			if !ok {
				break
			}
			s.climbing = c
			d := slices.Concat(c.cur.data[:ch.off], enc, c.cur.data[ch.off+ch.n:])
			if len(d) > maxMutant {
				d = d[:maxMutant]
			}
			return d, true
		}
	}
	return nil, false
}

// observe records the score the input stepped last reported. If it
// improved, the input becomes the one climbed from and the next step in
// the same direction is twice as large; if not, the climb starts again
// from a step of 1, or turns when a step of 1 missed.
func (c *climb) observe(data []byte, log *choiceLog, score float64) {
	switch {
	case score > c.cur.score:
		c.cur = scored{data: data, log: log.clone(), score: score}
		c.selectors = opSelectors(log)
		c.i = min(c.i, len(log.choices)-1)
		c.step = min(2*c.step, 1<<62)
		c.misses, c.gained = 0, true
	case c.step > 1:
		c.step = 1
	default:
		c.miss()
		if c.misses >= 2 {
			c.next()
		}
	}
}

// miss records that a step of 1 missed, and turns the climb around.
func (c *climb) miss() {
	c.step = 1
	c.misses++
	c.down = !c.down
}

// next moves the climb to the choice before the one it is stepping.
func (c *climb) next() {
	c.i--
	c.step, c.down, c.misses = 1, false, 0
}

// stepped returns the value of choice c moved up or down by step, held
// within the values c's kind and bound allow, or false if c cannot move
// that way: it is at its limit, has no bytes in the input to rewrite, or
// is not a climbable integer. Op-selector choices are filtered out by
// climb using span boundaries rather than by bound size.
func stepped(c choice, down bool, step uint64) (uint64, bool) {
	if c.n == 0 || c.over {
		return 0, false
	}
	var hi uint64
	switch {
	case c.kind == intNChoice && c.bound >= 2:
		hi = c.bound - 1
	case c.kind == uint64Choice:
		hi = math.MaxUint64
	default:
		return 0, false
	}
	switch {
	case down && c.value > 0:
		return c.value - min(step, c.value), true
	case !down && c.value < hi:
		return c.value + min(step, hi-c.value), true
	}
	return 0, false
}

// String reports the best score per label, in label order.
func (s *search) String() string {
	var b strings.Builder
	for i, label := range s.labels {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q=%g", label, s.best[label].score)
	}
	return b.String()
}

// hunt tries up to iters inputs from s with run, which reports the scores an
// input produced, the choices it decoded to, whether it passed, and
// whether to try another. Only a passing input guides the search.
func hunt(s *search, iters int, run func(i int, data []byte) (scores map[string]float64, log *choiceLog, ok, more bool)) {
	for i := range iters {
		data := s.next()
		scores, log, ok, more := run(i, data)
		if ok {
			s.observe(data, log, scores)
		} else if c := s.climbing; c != nil {
			// A failing step is a miss: proposing it again
			// would fail again, for the rest of the run.
			c.observe(nil, nil, math.Inf(-1))
		}
		if !more {
			return
		}
	}
}

// mutateChoice rewrites one logged choice in data to a different valid value
// using its self-delimiting encoding, preserving every other choice's framing.
func mutateChoice(rng *rand.Rand, data []byte, log *choiceLog) ([]byte, bool) {
	if log == nil || len(log.choices) == 0 {
		return nil, false
	}
	var editable []choice
	for _, c := range log.choices {
		if c.over || c.n == 0 || c.off+c.n > len(data) {
			continue
		}
		switch c.kind {
		case intNChoice:
			if c.bound > 1 {
				editable = append(editable, c)
			}
		case boolChoice, byteChoice:
			editable = append(editable, c)
		}
	}
	if len(editable) == 0 {
		return nil, false
	}
	c := editable[rng.Intn(len(editable))]
	var v uint64
	switch c.kind {
	case boolChoice:
		v = 1 - c.value
	case byteChoice:
		v = uint64(rng.Intn(255))
		if v >= c.value {
			v++
		}
	case intNChoice:
		if c.bound <= 256 {
			v = uint64(rng.Intn(int(c.bound - 1)))
			if v >= c.value {
				v++
			}
		} else {
			delta := uint64(1 + rng.Intn(16))
			if rng.Intn(2) == 0 && c.value >= delta {
				v = c.value - delta
			} else if c.value+delta < c.bound {
				v = c.value + delta
			} else if c.value >= delta {
				v = c.value - delta
			} else {
				v = uint64(rng.Int63n(int64(c.bound)))
			}
		}
	}
	enc, ok := encodeChoice(c, v)
	if !ok {
		return nil, false
	}
	out := slices.Concat(data[:c.off], enc, data[c.off+c.n:])
	if len(out) > maxMutant {
		out = out[:maxMutant]
	}
	return out, true
}

// mutate returns a copy of data with one to four byte-level edits. The
// edits include the selector values 0 to 3, which [Tape.IntN] decodes in a
// single byte, and duplicating a run of bytes, which repeats whatever ops
// those bytes decode to: an op sequence can only grow if its input does.
func mutate(rng *rand.Rand, data []byte) []byte {
	out := slices.Clone(data)
	for range 1 + rng.Intn(4) {
		if len(out) == 0 {
			out = append(out, byte(rng.Intn(256)))
			continue
		}
		i := rng.Intn(len(out))
		switch rng.Intn(6) {
		case 0:
			out[i] = byte(rng.Intn(256))
		case 1:
			out[i] = byte(rng.Intn(4))
		case 2:
			out[i] += byte(rng.Intn(17) - 8)
		case 3:
			n := 1 + rng.Intn(min(64, len(out)-i))
			at := rng.Intn(len(out) + 1)
			out = slices.Insert(out, at, slices.Clone(out[i:i+n])...)
		case 4:
			n := 1 + rng.Intn(min(16, len(out)-i))
			out = slices.Delete(out, i, i+n)
		case 5:
			ins := make([]byte, 1+rng.Intn(16))
			rng.Read(ins)
			out = slices.Insert(out, i, ins...)
		}
	}
	if len(out) > maxMutant {
		out = out[:maxMutant]
	}
	return out
}

// fuzzTargets is the highest score per label seen by [Machine.Fuzz] in this
// process, which is all Target can do there: the engine picks the inputs.
type fuzzTargets struct {
	mu   sync.Mutex
	best map[string]float64
}

// observe records scores and returns a log line for the labels whose best
// improved, or "" if none did.
func (f *fuzzTargets) observe(scores map[string]float64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var up []string
	for label, v := range scores {
		if old, ok := f.best[label]; ok && old >= v {
			continue
		}
		if f.best == nil {
			f.best = make(map[string]float64)
		}
		f.best[label] = v
		up = append(up, fmt.Sprintf("%q=%g", label, v))
	}
	if len(up) == 0 {
		return ""
	}
	slices.Sort(up)
	return "fuzztape: target max " + strings.Join(up, ", ")
}
