package fuzztape_test

import (
	"fmt"
	"os"
	"os/exec"

	"strings"
	"testing"

	"github.com/tmc/fuzztape"
)

// Health sets how little a passing Run may test. Here drain never
// applies, which Run would report as an op that never ran; listing it
// in AllowUnapplied says that is expected.
func ExampleHealth() {
	withTest("Health", func(t *testing.T) {
		fuzztape.Machine[*int]{
			Init: func(*fuzztape.T) *int { return new(int) },
			Ops: []fuzztape.Op[*int]{
				{Name: "add", Apply: func(t *fuzztape.T, n *int) { *n += t.IntN(10) }},
				{Name: "drain", When: func(n *int) bool { return *n < 0 }, Apply: func(_ *fuzztape.T, n *int) { *n = 0 }},
			},
			Health: fuzztape.Health{AllowUnapplied: []string{"drain"}},
		}.Run(t, 100)
		fmt.Println("failed:", t.Failed())
	})
	// Output: failed: false
}

// T.Target reports a score Run guides toward. Here pushes are rare
// next to pops, so random inputs seldom build a deep queue; reporting
// the depth guides later inputs toward deeper ones. The seed is fixed
// so the output is too.
func ExampleT_Target() {
	withTest("Target", func(t *testing.T) {
		deepest := 0
		fuzztape.Machine[*int]{
			Init: func(*fuzztape.T) *int { return new(int) },
			Ops: []fuzztape.Op[*int]{
				{Name: "push", Apply: func(t *fuzztape.T, n *int) {
					*n++
					deepest = max(deepest, *n)
					t.Target(float64(*n), "depth")
				}},
				{Name: "pop", Weight: 3, When: func(n *int) bool { return *n > 0 }, Apply: func(_ *fuzztape.T, n *int) { *n-- }},
			},
			MaxOps: 40,
		}.Run(t, 300)
		fmt.Println("depth 12 reached:", deepest >= 12)
	}, "-fuzztape.seed=1")
	// Output: depth 12 reached: true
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
	"Health": ExampleHealth,

	"Target": ExampleT_Target,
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
