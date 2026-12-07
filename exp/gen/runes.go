package gen

import (
	"unicode"

	"github.com/tmc/fuzztape"
)

type runeSpan struct {
	lo, hi, stride rune
	count          int
}

type runeTable struct {
	spans []runeSpan
	count int
}

// Rune returns a generator of runes drawn from tables. When multiple
// tables are given, Rune picks a table with equal weight and then
// draws uniformly among the runes in that table (weighting each range
// by its rune count rather than picking ranges uniformly). A zero tape
// yields the lowest code point of the first table, which is also where
// shrinking moves.
//
// UTF-16 surrogates (U+D800..U+DFFF) are excluded. It panics if tables
// is empty, if any table is nil, or if any table contains no legal
// runes.
func Rune(tables ...*unicode.RangeTable) fuzztape.Gen[rune] {
	if len(tables) == 0 {
		panic("gen: Rune called with no tables")
	}
	compiled := make([]runeTable, len(tables))
	for i, tab := range tables {
		if tab == nil {
			panic("gen: Rune called with a nil table")
		}
		rt := compileRuneTable(tab)
		if rt.count == 0 {
			panic("gen: Rune called with an empty table")
		}
		compiled[i] = rt
	}
	if len(compiled) == 1 {
		rt := compiled[0]
		return func(t *fuzztape.Tape) rune {
			return rt.at(t.IntN(rt.count))
		}
	}
	return func(t *fuzztape.Tape) rune {
		rt := compiled[t.IntN(len(compiled))]
		return rt.at(t.IntN(rt.count))
	}
}

func compileRuneTable(tab *unicode.RangeTable) runeTable {
	var rt runeTable
	add := func(lo, hi, stride rune) {
		if stride <= 0 || hi < lo {
			return
		}
		// Split around UTF-16 surrogates (0xd800..0xdfff) while preserving stride alignment.
		if lo < 0xd800 {
			end := min(hi, 0xd7ff)
			n := int((end-lo)/stride) + 1
			rt.spans = append(rt.spans, runeSpan{lo: lo, hi: end, stride: stride, count: n})
			rt.count += n
		}
		if hi > 0xdfff {
			start := lo
			if start <= 0xdfff {
				// Advance start to the first stride-aligned rune >= 0xe000.
				rem := (0xe000 - lo) % stride
				start = 0xe000
				if rem != 0 {
					start += stride - rem
				}
			}
			if start <= hi {
				n := int((hi-start)/stride) + 1
				rt.spans = append(rt.spans, runeSpan{lo: start, hi: hi, stride: stride, count: n})
				rt.count += n
			}
		}
	}
	for _, r := range tab.R16 {
		add(rune(r.Lo), rune(r.Hi), rune(r.Stride))
	}
	for _, r := range tab.R32 {
		add(rune(r.Lo), rune(r.Hi), rune(r.Stride))
	}
	return rt
}

func (rt runeTable) at(i int) rune {
	for _, s := range rt.spans {
		if i < s.count {
			return s.lo + rune(i)*s.stride
		}
		i -= s.count
	}
	last := rt.spans[len(rt.spans)-1]
	return last.lo + rune(last.count-1)*last.stride
}
