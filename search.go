package fuzztape

import (
	"sync"

	"github.com/tmc/fuzztape/internal/steering"
)

// Feature reports that the current input exhibited a coverage feature:
// key, in the namespace kind. [Machine.Run] keeps a passing input that
// reports a feature no earlier input reported, and spends part of its
// budget on mutants of it, as it does for an input that reaches a new
// edge under -d=libfuzzer. Run needs no coverage build to be guided by
// features: it starts guiding at the first input that reports one.
//
// Feature is for coverage the compiler does not see: a decision taken
// by an interpreted template or a Starlark program, the condition vector
// of a compound boolean expression, a protocol state reached. Kind
// separates the layers that report features, so equal keys from two
// layers are distinct features, and names them in Run's census; "" is
// an ordinary kind. An input that reports a feature more than once
// counts it once.
//
// Report a bounded abstraction, such as a decision's condition vector or
// a parser's stage, not an open-ended value such as a path or a raw
// input: every distinct key is new, so a kind with unbounded keys keeps
// nearly every input and crowds out the ones that reached new code.
// Run records at most 1024 distinct keys of each kind; past that, a
// kind's new keys keep no input, and Run's census marks the kind full.
//
// Outside Run's search — under [Machine.Exec] and [Machine.Fuzz], and
// while replaying and shrinking — Feature does nothing. Like
// [T.Target], it may be called from any goroutine.
func (t *T) Feature(kind string, key uint64) {
	if t.log == nil || t.log.feats == nil {
		return
	}
	t.log.feats.add(kind, key)
}

// A feature is one key reported to T.Feature, with its kind.
type feature struct {
	kind string
	key  uint64
}

// A featureLog collects the features one input reports.
type featureLog struct {
	mu sync.Mutex
	fs []feature
}

func (l *featureLog) add(kind string, key uint64) {
	l.mu.Lock()
	l.fs = append(l.fs, feature{kind, key})
	l.mu.Unlock()
}

// reset empties l for the next input, keeping its storage.
func (l *featureLog) reset() {
	l.mu.Lock()
	l.fs = l.fs[:0]
	l.mu.Unlock()
}

// any reports whether the input reported a feature.
func (l *featureLog) any() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.fs) > 0
}

// hash combines f's kind and key into the key the guide records:
// FNV-1a over kind, then the splitmix64 finalizer over that and key,
// so that nearby keys of one kind do not cluster.
func (f feature) hash() uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(f.kind); i++ {
		h ^= uint64(f.kind[i])
		h *= 1099511628211
	}
	h ^= f.key + 0x9e3779b97f4a7c15
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

// draws returns the reads log recorded, labeled by their spans.
func draws(log *choiceLog) []steering.Draw {
	ds := make([]steering.Draw, len(log.choices))
	for i, c := range log.choices {
		ds[i] = steering.Draw{Kind: c.kind.String(), Bound: c.bound, Value: c.value, Off: c.off, Len: c.n}
	}
	// Spans are recorded as they open, so an inner span comes after the
	// spans around it and its label is written last.
	for _, s := range log.spans {
		end := s.end
		if end < 0 || end > len(ds) {
			end = len(ds)
		}
		for i := s.start; i < end; i++ {
			ds[i].Label = s.label
		}
	}
	// An op's span opens at the read that selects it.
	for i := range opSelectors(log) {
		ds[i].Label = ""
	}
	return ds
}

// maxProposals bounds the inputs one call of a proposal function adds.
const maxProposals = maxCmpMutants
