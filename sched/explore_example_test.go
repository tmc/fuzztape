package sched_test

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/tmc/fuzztape/sched"
)

func ExampleExplore() {
	withTest("Explore", func(t *testing.T) {
		// Two workers share x. The third uses a separate counter.
		seen := make(map[int]bool)
		sched.Explore(t, func(a, b string) bool { return a == b }, func(t *testing.T, s *sched.Scheduler) func() {
			var x, y int
			s.Go("x", func() { x = 1 })
			s.Go("x", func() { x = 2 })
			s.Go("y", func() { y++ })
			return func() {
				if y != 1 {
					t.Fatalf("y = %d, want 1", y)
				}
				seen[x] = true
			}
		})
		fmt.Println(seen[1], seen[2])
	})
	// Output: true true
}

func ExampleScheduler_YieldAt() {
	withTest("YieldAt", func(t *testing.T) {
		// Reads commute. A write conflicts with either kind of access.
		dependent := func(a, b string) bool { return a == "write" || b == "write" }
		seen := make(map[int]bool)
		sched.Explore(t, dependent, func(t *testing.T, s *sched.Scheduler) func() {
			var n int
			for range 2 {
				s.Go("read", func() {
					v := n
					s.YieldAt("write")
					n = v + 1
				})
			}
			return func() { seen[n] = true }
		})
		fmt.Println("lost update:", seen[1])
		fmt.Println("both updates:", seen[2])
	})
	// Output:
	// lost update: true
	// both updates: true
}

// Go examples have no *testing.T. Run the example in a child test so it
// gets a real test handle and go test can still check its printed output.
func withTest(name string, f func(*testing.T)) {
	if exampleT != nil {
		f(exampleT)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDocExample$")
	cmd.Env = append(os.Environ(), "FUZZTAPE_SCHED_EXAMPLE="+name)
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

func TestDocExample(t *testing.T) {
	defer func() { exampleT = nil }()
	switch os.Getenv("FUZZTAPE_SCHED_EXAMPLE") {
	case "Scheduler":
		exampleT = t
		Example()
	case "Explore":
		exampleT = t
		ExampleExplore()
	case "YieldAt":
		exampleT = t
		ExampleScheduler_YieldAt()
	}
}
