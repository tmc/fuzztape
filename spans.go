package fuzztape

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
)

// spliceRounds is the number of span mutants [Machine.Run] tries after
// each random input that passed. Hegel tries up to five.
const spliceRounds = 1

// A region is the bytes of the input that one span or one choice decoded
// from: input[start:end].
type region struct{ start, end int }

// hasHighEntropySpan reports whether log contains composite multi-choice op
// spans (2..16 choices) or wide scalar argument choices (uint64, bytes, or
// IntN with bound > 256) where span splicing creates collisions that random
// draws rarely achieve on their own.
func hasHighEntropySpan(log *choiceLog) bool {
	if log == nil {
		return false
	}
	multi := 0
	for k, s := range log.spans {
		if k == 0 && s.label == "Init" || s.depth != 0 || s.end > len(log.choices) {
			continue
		}
		start := s.start + 1
		if start >= s.end || log.choices[s.end-1].over {
			continue
		}
		if s.end-start >= 2 && s.end-start <= 16 {
			multi++
			if multi >= 2 {
				return true
			}
		}
		for idx := start; idx < s.end; idx++ {
			ch := log.choices[idx]
			if ch.kind == uint64Choice || ch.kind == bytesChoice || (ch.kind == intNChoice && ch.bound > 256) {
				return true
			}
		}
	}
	return false
}

// regionsWithSig returns the regions of log's spans and choices that can be
// copied over one another, grouped so that the members of a group decode
// alike: spans by label and the kind and bound of their first choice,
// and choices by kind and bound. Groups with fewer than two members are
// left out, and the groups are in a fixed order, so that a choice among
// them made with a seeded source is reproducible.
//
// An op's span is taken without its first choice, the IntN selecting
// the op, which is left out of the choices too. The selector's bound is
// the number of ops enabled at that step, so its bytes copied to a step
// where When guards enable others would select another op, or, being a
// short encoding where a long one was, misalign every choice after it.
// Copying the rest of the span copies the op's arguments.
//
// The Init span, which every input has exactly once, is left out, as is
// any span or choice that ran past the end of the input, whose bytes are
// not all in it.
//
// It also returns the indices of the cross-op multi-choice "sig" groups,
// so that spliceSpans can prefer reusing composite values.
func regionsWithSig(log *choiceLog) ([][]region, []int) {
	byKey := map[string][]region{}
	var keys []string
	add := func(key string, r region) {
		if _, ok := byKey[key]; !ok {
			keys = append(keys, key)
		}
		byKey[key] = append(byKey[key], r)
	}
	selector := map[int]bool{}
	for k, s := range log.spans {
		if k == 0 && s.label == "Init" || s.start >= s.end || s.end > len(log.choices) {
			continue
		}
		start := s.start
		if s.depth == 0 {
			selector[start] = true
			start++
		}
		if start >= s.end {
			continue
		}
		first, last := log.choices[start], log.choices[s.end-1]
		if last.over {
			continue
		}
		r := region{first.off, last.off + last.n}
		add(fmt.Sprintf("span %s %v %d", s.label, first.kind, first.bound), r)
		if s.depth == 0 && s.end-start >= 2 && s.end-start <= 16 {
			var sig strings.Builder
			sig.WriteString("sig")
			for idx := start; idx < s.end; idx++ {
				ch := log.choices[idx]
				fmt.Fprintf(&sig, " %d:%d", ch.kind, ch.bound)
			}
			add(sig.String(), r)
		}
	}
	for i, c := range log.choices {
		if c.over || c.kind == boolChoice || selector[i] {
			continue
		}
		add(fmt.Sprintf("%v %d", c.kind, c.bound), region{c.off, c.off + c.n})
	}
	var groups [][]region
	var sigIdx []int
	for _, k := range keys {
		if g := byKey[k]; len(g) >= 2 {
			if strings.HasPrefix(k, "sig ") || strings.HasPrefix(k, "uint64 ") || strings.HasPrefix(k, "bytes ") {
				sigIdx = append(sigIdx, len(groups))
			}
			groups = append(groups, g)
		}
	}
	return groups, sigIdx
}

// spliceSpans returns a mutant of data, whose decoding log recorded, made
// by copying the bytes of one span or choice over another of its group:
// the arguments of two ops of the same name, or two draws of the same
// kind and bound, made equal. It returns false if log has no group, or if the mutant would
// decode exactly as data does.
//
// The mutant keeps data up to the end of what log consumed, then gets
// fresh random bytes from rng, so that a mutant whose decoding takes a
// new path past the edit has input left to take it with.
//
// This is Hegel's span mutation (libhegel test_runner.rs,
// try_span_mutation), on bytes: the tape's choices are self-delimiting,
// so copying the bytes of a whole choice or span copies its values.
func spliceSpans(rng *rand.Rand, data []byte, log *choiceLog) ([]byte, bool) {
	groups, sigIdx := regionsWithSig(log)
	if len(groups) == 0 {
		return nil, false
	}
	used := log.consumed()
	var g []region
	if earlyMixEnabled && len(sigIdx) > 0 && rng.Intn(2) == 0 {
		g = groups[sigIdx[rng.Intn(len(sigIdx))]]
	} else {
		g = groups[rng.Intn(len(groups))]
	}
	i := rng.Intn(len(g))
	var j int
	if len(g) > 4 && rng.Intn(4) != 0 {
		lo := max(0, i-4)
		hi := min(len(g)-1, i+4)
		j = lo + rng.Intn(hi-lo)
		if j >= i {
			j++
		}
	} else {
		j = rng.Intn(len(g) - 1)
		if j >= i {
			j++
		}
	}
	a, b := g[i], g[j]
	if a.start > b.start || a.start == b.start && a.end < b.end {
		// a comes first, or holds b if they start together.
		a, b = b, a
	}
	var out []byte
	switch {
	case b.end <= a.end:
		// b is inside a, as an elem of a SliceOf is: repeat the
		// part of a before b, which nests a in itself once more.
		out = slices.Concat(data[:b.start], data[a.start:used])
	default:
		donor := a
		if rng.Intn(2) == 0 {
			donor = b
		}
		d := data[donor.start:donor.end]
		out = slices.Concat(data[:a.start], d, data[a.end:b.start], d, data[b.end:used])
	}
	if used < len(data) && len(out) >= used && slices.Equal(out[:used], data[:used]) {
		// data stopped before its end, so with the same prefix the
		// mutant would stop at the same place.
		return nil, false
	}
	tail := make([]byte, rng.Intn(128))
	rng.Read(tail)
	out = append(out, tail...)
	if len(out) > maxMutant {
		out = out[:maxMutant]
	}
	return out, true
}
