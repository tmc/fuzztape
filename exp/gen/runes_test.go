package gen

import (
	"math/rand"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/tmc/fuzztape"
)

func TestRunesTablesAndShrinking(t *testing.T) {
	// Zero tape yields the lowest code point of the first table.
	if got := Rune(unicode.Digit, unicode.Greek)(fuzztape.New(nil)); got != '0' {
		t.Errorf("Rune(Digit, Greek) zero tape = %q (%U), want '0'", got, got)
	}
	if got := Rune(unicode.Greek)(fuzztape.New(nil)); got != 'Ͱ' {
		t.Errorf("Rune(Greek) zero tape = %q (%U), want U+0370", got, got)
	}

	// Uniformity within unicode.L: single-rune ranges are ~0.1% of letters,
	// so they must not be hit at the ~21% rate of range-uniform picking.
	singleton := map[rune]bool{}
	for _, r := range unicode.L.R16 {
		if r.Lo == r.Hi {
			singleton[rune(r.Lo)] = true
		}
	}
	for _, r := range unicode.L.R32 {
		if r.Lo == r.Hi {
			singleton[rune(r.Lo)] = true
		}
	}
	g := Rune(unicode.L)
	rng := rand.New(rand.NewSource(1))
	hits := 0
	const draws = 5000
	for range draws {
		d := make([]byte, 16)
		rng.Read(d)
		r := g(fuzztape.New(d))
		if !utf8.ValidRune(r) || !unicode.Is(unicode.L, r) {
			t.Fatalf("Rune(unicode.L) produced invalid or non-L rune %U", r)
		}
		if singleton[r] {
			hits++
		}
	}
	// Uniformly over ~145k letters with IntN skew, singleton hits should be well below 5%
	// (range-uniform picking hits ~21%).
	if float64(hits)/draws > 0.05 {
		t.Errorf("singleton letter rate = %.2f%% (%d/%d), want < 5%%", 100*float64(hits)/draws, hits, draws)
	}

	// Multi-table weighting: each table gets equal weight regardless of table size.
	multi := Rune(unicode.ASCII_Hex_Digit, unicode.L)
	hexHits := 0
	for range 2000 {
		d := make([]byte, 16)
		rng.Read(d)
		if unicode.Is(unicode.ASCII_Hex_Digit, multi(fuzztape.New(d))) {
			hexHits++
		}
	}
	if hexHits < 600 || hexHits > 1400 {
		t.Errorf("ASCII_Hex_Digit hits in Rune(ASCII_Hex_Digit, L) = %d/2000, want ~1000 (equal table weight)", hexHits)
	}
}

func TestRunesPanics(t *testing.T) {
	empty := &unicode.RangeTable{}
	surrogatesOnly := &unicode.RangeTable{R16: []unicode.Range16{{Lo: 0xd800, Hi: 0xdfff, Stride: 1}}}
	cases := [][]*unicode.RangeTable{
		nil,
		{nil},
		{empty},
		{surrogatesOnly},
	}
	for i, tc := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("case %d: Rune did not panic", i)
				}
			}()
			Rune(tc...)
		}()
	}
}
