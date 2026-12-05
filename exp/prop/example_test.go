package prop_test

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/prop"
)

// Check checks a property of single inputs. Here, sorting is idempotent.
func ExampleCheck() {
	withTest("Check", func(t *testing.T) {
		prop.Check(t, 200, func(t *fuzztape.T) {
			s := fuzztape.SliceOf(fuzztape.IntRange(-9, 9), 8)(t.Tape)
			once := slices.Sorted(slices.Values(s))
			twice := slices.Sorted(slices.Values(once))
			if !slices.Equal(once, twice) {
				t.Fatalf("sort(sort(%v)) = %v, want %v", s, twice, once)
			}
		})
		fmt.Println("failed:", t.Failed())
	})
	// Output: failed: false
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

	"Check": ExampleCheck,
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
