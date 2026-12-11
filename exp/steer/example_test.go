package steer_test

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/steer"
)

// Run tries a known word in place of each 64-bit draw.
func ExampleRun() {
	withTest("Run", func(t *testing.T) {
		const word = 0x5a7e9c1b
		found := false
		m := fuzztape.Machine[int]{
			Init: func(*fuzztape.T) int { return 0 },
			Ops: []fuzztape.Op[int]{{Name: "word", Apply: func(t *fuzztape.T, _ int) {
				if t.Uint64() == word {
					found = true
				}
			}}},
		}
		steer.Run(t, m, 100, func(in steer.Input) [][]byte {
			for i, d := range in.Draws {
				if d.Kind == "uint64" {
					if p, ok := in.Patch(i, word); ok {
						return [][]byte{p}
					}
				}
			}
			return nil
		})
		fmt.Println("found:", found)
	}, "-fuzztape.seed=1")
	// Output: found: true
}

// Go examples have no *testing.T. withTest runs the example in a child
// test so it gets a real test handle, and go test still checks what it
// prints. args are extra flags for the child.
func withTest(name string, f func(*testing.T), args ...string) {
	if exampleT != nil {
		f(exampleT)
		return
	}
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestDocExample$"}, args...)...)
	cmd.Env = append(os.Environ(), "FUZZTAPE_EXAMPLE="+name)
	out, err := cmd.CombinedOutput()
	if err != nil {
		panic(fmt.Sprintf("run example: %v\n%s", err, out))
	}
	output, _, ok := strings.Cut(string(out), "\nPASS\n")
	if !ok {
		panic(fmt.Sprintf("missing example output: %s", out))
	}
	fmt.Println(output)
}

var exampleT *testing.T // set only in the child

var docExamples = map[string]func(){
	"Run": ExampleRun,
}

func TestDocExample(t *testing.T) {
	f := docExamples[os.Getenv("FUZZTAPE_EXAMPLE")]
	if f == nil {
		t.Skip("runs an example's body in a child process")
	}
	exampleT = t
	defer func() { exampleT = nil }()
	f()
}
