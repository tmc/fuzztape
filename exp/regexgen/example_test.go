package regexgen_test

import (
	"fmt"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/regexgen"
)

// MustMatching generates strings matching the whole pattern. The empty
// tape decodes to a shortest match, which is where shrinking heads.
func ExampleMustMatching() {
	g := regexgen.MustMatching(`[a-z]{3}-[0-9]+`)
	fmt.Println(g(fuzztape.New(nil)))
	// Output:
	// aaa-0
}

// Matching reports a pattern it cannot generate from, such as one that
// needs a word boundary, rather than panicking.
func ExampleMatching() {
	_, err := regexgen.Matching(`\bword\b`)
	fmt.Println(err)
	// Output:
	// regexgen: "\\bword\\b": unsupported empty-width assertion in \b
}
