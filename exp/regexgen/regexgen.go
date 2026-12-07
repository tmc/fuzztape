// Package regexgen generates strings that match a regular expression,
// for fuzztape tests. It is experimental and may change or be removed.
//
//	email := regexgen.MustMatching(`[a-z]+@[a-z]+\.(com|org)`)
//	addr := email(t.Tape)
package regexgen

import (
	"errors"
	"fmt"
	"regexp/syntax"
	"slices"
	"unicode"

	"github.com/tmc/fuzztape"
)

// maxRepeat bounds the repetitions drawn for *, + and {n,}: an unbounded
// operator yields between its minimum and maxRepeat more.
const maxRepeat = 8

var errNoMatch = errors.New("pattern matches nothing")

// Matching returns a generator of strings matching the whole of pattern,
// which uses the syntax of package [regexp]. The match is always fully
// anchored: every generated string s satisfies
// regexp.MustCompile(`^(?:` + pattern + `)$`).MatchString(s). To use a
// compiled *regexp.Regexp re, pass re.String().
//
// Shrinking moves toward a shortest match: fewer repetitions (each
// repetition is its own [fuzztape.Tape.Span]), the first alternative,
// and the lowest code point of each character class or case-folded
// (?i) literal. The operators *, + and {n,} repeat at most 8 times
// beyond their minimum; explicit {n,m} bounds are honored as written.
// UTF-16 surrogates are excluded from every class.
//
// Matching returns an error if pattern does not parse or matches
// nothing, or if it uses an empty-width assertion anywhere except as a
// leading ^ or \A or a trailing $ or \z, where anchoring makes it
// redundant: \b, \B, and interior ^ or $ are not supported.
func Matching(pattern string) (fuzztape.Gen[string], error) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("regexgen: %w", err)
	}
	n, err := compile(trimAnchors(re))
	if err != nil {
		return nil, fmt.Errorf("regexgen: %q: %w", pattern, err)
	}
	return func(t *fuzztape.Tape) string {
		var b []rune
		t.Span("regexgen", func() { b = n.gen(t, b) })
		return string(b)
	}, nil
}

// MustMatching is like [Matching] but panics if the pattern is not
// supported. It is for patterns written in the test, as most are.
func MustMatching(pattern string) fuzztape.Gen[string] {
	g, err := Matching(pattern)
	if err != nil {
		panic(err)
	}
	return g
}

// A node is a regexp/syntax node prepared for generation.
type node struct {
	op       syntax.Op
	label    string // span label: the node's own source
	runes    []rune // literal, or class ranges as lo, hi pairs
	count    int    // class: number of runes in runes' ranges
	fold     bool   // literal: (?i)
	min, max int    // repeat bounds
	sub      []*node
}

func compile(re *syntax.Regexp) (*node, error) {
	n := &node{op: re.Op, label: re.String(), min: re.Min, max: re.Max}
	for _, s := range re.Sub {
		c, err := compile(s)
		if err != nil {
			return nil, err
		}
		n.sub = append(n.sub, c)
	}
	switch re.Op {
	case syntax.OpNoMatch:
		return nil, errNoMatch
	case syntax.OpWordBoundary, syntax.OpNoWordBoundary, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText:
		return nil, fmt.Errorf("unsupported empty-width assertion in %s", re)
	case syntax.OpLiteral:
		n.runes = re.Rune
		n.fold = re.Flags&syntax.FoldCase != 0
	case syntax.OpAnyCharNotNL:
		n.op = syntax.OpCharClass
		n.runes = []rune{' ', '~', 0, '\n' - 1, '\n' + 1, ' ' - 1, '~' + 1, unicode.MaxRune}
	case syntax.OpAnyChar:
		n.op = syntax.OpCharClass
		n.runes = []rune{' ', '~', 0, ' ' - 1, '~' + 1, unicode.MaxRune}
	case syntax.OpCharClass:
		n.runes = re.Rune
	case syntax.OpStar:
		n.op, n.min, n.max = syntax.OpRepeat, 0, -1
	case syntax.OpPlus:
		n.op, n.min, n.max = syntax.OpRepeat, 1, -1
	case syntax.OpQuest:
		n.op, n.min, n.max = syntax.OpRepeat, 0, 1
	}
	if n.op == syntax.OpRepeat && n.max < 0 {
		n.max = n.min + maxRepeat
	}
	if n.op == syntax.OpCharClass {
		n.runes = noSurrogates(n.runes)
		for i := 0; i < len(n.runes); i += 2 {
			n.count += int(n.runes[i+1]-n.runes[i]) + 1
		}
		if n.count == 0 {
			return nil, errNoMatch
		}
	}
	return n, nil
}

// noSurrogates returns ranges without UTF-16 surrogates (D800-DFFF),
// which are not valid UTF-8 runes and which negated classes include.
func noSurrogates(r []rune) []rune {
	var out []rune
	for i := 0; i < len(r); i += 2 {
		lo, hi := r[i], r[i+1]
		if lo < 0xd800 {
			out = append(out, lo, min(hi, 0xd7ff))
		}
		if hi > 0xdfff {
			out = append(out, max(lo, 0xe000), hi)
		}
	}
	return out
}

func (n *node) gen(t *fuzztape.Tape, b []rune) []rune {
	switch n.op {
	case syntax.OpLiteral:
		for _, r := range n.runes {
			if n.fold {
				r = foldRune(t, r)
			}
			b = append(b, r)
		}
	case syntax.OpCharClass:
		i := t.IntN(n.count)
		for j := 0; j < len(n.runes); j += 2 {
			if w := int(n.runes[j+1]-n.runes[j]) + 1; i >= w {
				i -= w
				continue
			}
			b = append(b, n.runes[j]+rune(i))
			break
		}
	case syntax.OpCapture:
		b = n.sub[0].gen(t, b)
	case syntax.OpConcat:
		for _, s := range n.sub {
			b = s.gen(t, b)
		}
	case syntax.OpAlternate:
		t.Span(n.label, func() { b = n.sub[t.IntN(len(n.sub))].gen(t, b) })
	case syntax.OpRepeat:
		// Laid out as SliceOf is: a count followed by one span per
		// repetition, so the shrinker deletes a repetition by lowering
		// the count and cutting its span together.
		t.Span(n.label, func() {
			k := n.min + t.IntN(n.max-n.min+1)
			for range k {
				t.Span(n.sub[0].label, func() { b = n.sub[0].gen(t, b) })
			}
		})
	}
	// OpEmptyMatch produces nothing.
	return b
}

// trimAnchors removes a leading ^ or \A and a trailing $ or \z from re,
// which are true of every anchored match.
func trimAnchors(re *syntax.Regexp) *syntax.Regexp {
	begin := func(r *syntax.Regexp) bool { return r.Op == syntax.OpBeginText || r.Op == syntax.OpBeginLine }
	end := func(r *syntax.Regexp) bool { return r.Op == syntax.OpEndText || r.Op == syntax.OpEndLine }
	if begin(re) || end(re) {
		return &syntax.Regexp{Op: syntax.OpEmptyMatch}
	}
	if re.Op != syntax.OpConcat {
		return re
	}
	sub := re.Sub
	if len(sub) > 0 && begin(sub[0]) {
		sub = sub[1:]
	}
	if len(sub) > 0 && end(sub[len(sub)-1]) {
		sub = sub[:len(sub)-1]
	}
	c := *re
	c.Sub = sub
	return &c
}

// foldRune returns one of the runes that fold to r under Unicode simple
// case folding, ordered by ascending code point so both folded literals
// and folded character classes shrink to the lowest code point.
func foldRune(t *fuzztape.Tape, r rune) rune {
	orbit := []rune{r}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		orbit = append(orbit, f)
	}
	if len(orbit) == 1 {
		return r
	}
	slices.Sort(orbit)
	return orbit[t.IntN(len(orbit))]
}
