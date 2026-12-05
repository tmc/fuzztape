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
// after Löscher and Sagonas, "Targeted property-based testing", ISSTA 2017),
// reduced to a hill climb over input bytes.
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
}

// maxMutant bounds the length of an input a mutation produces. Mutation
// grows inputs to reach longer op sequences; without a bound a climb on a
// score that rewards length grows them without limit.
const maxMutant = 4096

// A search generates the inputs [Machine.Run] tries.
//
// Most inputs are drawn from cases, in the order Run has always drawn
// them. After a random input passes, the next spliceRounds inputs are
// span mutants of it (see spliceSpans), which copy one op or drawn value
// of the input over another of the same name or kind: what a failure
// needing two ops to agree on a value requires, and random bytes almost
// never supply.
//
// Once some input reports a [T.Target] score, and after the first quarter
// of the budget, three inputs in four are mutants of the best input for
// one label, the labels taken in turn; the fourth is generated as above,
// which keeps exploring and can displace a best input on its own.
//
// Mutation draws from mut, a stream separate from cases, so neither
// splicing nor guidance shifts the random inputs.
type search struct {
	cases  *rand.Rand
	mut    *rand.Rand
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
}

type scored struct {
	data  []byte
	log   *choiceLog
	score float64
}

func newSearch(seed int64, iters int) *search {
	return &search{
		cases: rand.New(rand.NewSource(seed)),
		mut:   rand.New(rand.NewSource(seed ^ 0x5eed7a26e7)),
		iters: iters,
		best:  make(map[string]scored),
	}
}

// next returns the next input to try.
func (s *search) next() []byte {
	i := s.n
	s.n++
	s.random = false
	if len(s.labels) > 0 && i >= s.iters/4 && s.mut.Intn(4) != 0 {
		label := s.labels[s.turn%len(s.labels)]
		s.turn++
		return mutate(s.mut, s.best[label].data)
	}
	for s.splices > 0 {
		s.splices--
		if d, ok := spliceSpans(s.mut, s.splice.data, s.splice.log); ok {
			return d
		}
	}
	s.random = true
	data := make([]byte, 16+s.cases.Intn(496))
	s.cases.Read(data)
	return data
}

// observe records that data, the input next last returned, passed, with
// log the choices it decoded to and scores the scores it reported. A
// score at least as high as the best for its label replaces it: accepting
// ties lets the climb drift across plateaus, where no single byte edit
// raises the score.
func (s *search) observe(data []byte, log *choiceLog, scores map[string]float64) {
	if s.random && log != nil {
		s.splice = scored{data: data, log: log}
		s.splices = spliceRounds
	}
	for label, v := range scores {
		b, ok := s.best[label]
		if !ok {
			i, _ := slices.BinarySearch(s.labels, label)
			s.labels = slices.Insert(s.labels, i, label)
		}
		if !ok || v >= b.score {
			s.best[label] = scored{data: data, log: log, score: v}
		}
	}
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
		}
		if !more {
			return
		}
	}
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
