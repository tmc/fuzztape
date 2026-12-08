// Command seedrun runs a Machine.Run through testing.Main, outside go
// test, and prints a hash of every value its cases drew. fuzztape's
// seed tests run it twice with one FUZZTAPE_SEED and compare.
package main

import (
	"fmt"
	"hash/fnv"
	"testing"

	"github.com/tmc/fuzztape"
)

func main() {
	testing.Main(func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "TestSeedRun", F: run}}, nil, nil)
}

func run(t *testing.T) {
	h := fnv.New64a()
	m := fuzztape.Machine[*int]{
		Name: "seedrun",
		Init: func(*fuzztape.T) *int { return new(int) },
		Ops: []fuzztape.Op[*int]{{Name: "draw", Apply: func(t *fuzztape.T, _ *int) {
			fmt.Fprint(h, t.IntN(1000), ",")
		}}},
	}
	m.Run(t, 50)
	fmt.Printf("hash %x\n", h.Sum64())
}
