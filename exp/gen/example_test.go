package gen_test

import (
	"fmt"
	"unicode"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/gen"
)

// Float64Range generates finite float64 values in [lo, hi], shrinking
// toward the integer in range nearest zero.
func ExampleFloat64Range() {
	g := gen.Float64Range(-10, 10)
	fmt.Println(g(fuzztape.New(nil)))
	// Selector 0 (integer branch), Bool false (+), IntN(11) boundary 1 -> 1.
	fmt.Println(g(fuzztape.New([]byte{0, 0, 1})))
	// Output:
	// 0
	// 1
}

// Rune draws runes from Unicode range tables; compose it with SliceOf
// and Map to build strings over specific scripts or categories.
func ExampleRune() {
	greekWord := fuzztape.Map(
		fuzztape.SliceOf(gen.Rune(unicode.Greek), 4),
		func(rs []rune) string { return string(rs) },
	)
	fmt.Println(greekWord(fuzztape.New([]byte{1, 0})))
	// Output:
	// Ͱ
}
