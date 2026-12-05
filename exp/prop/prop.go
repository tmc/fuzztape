// Package prop checks single-input properties with a fuzztape machine.
// It is experimental and may change or be removed.
package prop

import (
	"testing"

	"github.com/tmc/fuzztape"
)

// Check checks a property of single inputs: it calls f with iters
// pseudo-random inputs, as [fuzztape.Machine.Run] runs cases, and f draws what it
// needs from its [fuzztape.T] and reports a violation with [fuzztape.T.Fatalf]. Like Run,
// Check first replays the failing inputs saved for the test, and shrinks
// and saves a new failing input, under the directory [fuzztape.Machine.Name]
// describes for an empty Name: testdata/fuzz/ and the test's name, with
// '/' written as %2F.
//
// Check is shorthand for a fuzztape.Machine with one op that calls f and MaxOps 1.
func Check(t *testing.T, iters int, f func(*fuzztape.T)) {
	t.Helper()
	if f == nil {
		t.Fatal("prop: nil property")
	}
	fuzztape.Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*fuzztape.T) struct{} { return struct{}{} },
		Ops: []fuzztape.Op[struct{}]{{
			Name:  "prop",
			Apply: func(t *fuzztape.T, _ struct{}) { f(t) },
		}},
	}.Run(t, iters)
}
