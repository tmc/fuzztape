package fuzztape_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/corpus"
)

// ExecTest runs a single input with virtual time.
func ExampleMachine_ExecTest() {
	withTest("ExecTest", func(t *testing.T) {
		m := fuzztape.Machine[int]{
			Bubble: true,
			Init:   func(*fuzztape.T) int { return 0 },
			Ops: []fuzztape.Op[int]{
				{Name: "wait", Apply: func(*fuzztape.T, int) { time.Sleep(time.Second) }},
			},
		}
		r := m.ExecTest(t, []byte{0})
		fmt.Println(r.Records[0].Name, r.Failure)
	})
	// Output: wait <nil>
}

// OnExec sees each input, including a replay.
func ExampleMachine_OnExec() {
	withTest("OnExec", func(t *testing.T) {
		m := fuzztape.Machine[int]{
			Init: func(*fuzztape.T) int { return 0 },
			Ops: []fuzztape.Op[int]{
				{Name: "read", Apply: func(t *fuzztape.T, _ int) { t.Byte() }},
			},
			OnExec: func(data []byte, r fuzztape.Result) {
				fmt.Printf("%x: %d ops\n", data, len(r.Records))
			},
		}
		m.Replay(t, []byte{0, 7, 0, 8})
	})
	// Output: 00070008: 2 ops
}

// Run records the state after each op when replaying a saved input.
// The random case that follows has no snapshots.
func ExampleRecord_State() {
	withTest("State", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if _, err := corpus.Save("testdata/fuzz/FuzzPut", []byte{0, 7, 0, 8}); err != nil {
			t.Fatal(err)
		}
		fuzztape.Machine[[]byte]{
			Name: "FuzzPut",
			Init: func(*fuzztape.T) []byte { return []byte{0} },
			Ops: []fuzztape.Op[[]byte]{
				{Name: "put", Apply: func(t *fuzztape.T, b []byte) { b[0] = t.Byte() }},
			},
			OnExec: func(_ []byte, r fuzztape.Result) {
				for _, op := range r.Records {
					if op.State != "" {
						fmt.Println(op.Name, op.State)
					}
				}
			},
		}.Run(t, 1)
	})
	// Output:
	// put [7]
	// put [8]
}

// OmitState in Init leaves Record.State empty when a saved input is
// replayed: the seed {0, 7} runs put without formatting the state.
func ExampleT_OmitState() {
	withTest("OmitState", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if _, err := corpus.Save("testdata/fuzz/FuzzPut", []byte{0, 7}); err != nil {
			t.Fatal(err)
		}
		fuzztape.Machine[[]byte]{
			Name: "FuzzPut",
			Init: func(t *fuzztape.T) []byte {
				t.OmitState()
				return []byte{0}
			},
			Ops: []fuzztape.Op[[]byte]{
				{Name: "put", Apply: func(t *fuzztape.T, b []byte) { b[0] = t.Byte() }},
			},
			OnExec: func(data []byte, r fuzztape.Result) {
				if bytes.Equal(data, []byte{0, 7}) {
					fmt.Printf("%s %q\n", r.Records[0].Name, r.Records[0].State)
				}
			},
		}.Run(t, 1)
	})
	// Output: put ""
}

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

// T.Feature reports progress that edge coverage cannot see. Here a
// dial must be turned to ten values in order, and every turn runs the
// same code whether or not it advanced; reporting the stage makes Run
// keep each input that reached a new one and spend part of its budget
// on mutants of those. A feature helps when each step forward is a
// small change to an input that reached the step before; it raises
// the odds of the next step, it does not solve the lock. Without the
// Feature call this seed stops at stage 5. No coverage build is needed.
func ExampleT_Feature() {
	withTest("Feature", func(t *testing.T) {
		combo := []int{7, 12, 3, 9, 15, 1, 6, 10, 4, 13}
		stage := 0
		fuzztape.Machine[*int]{
			Init: func(*fuzztape.T) *int { return new(int) },
			Ops: []fuzztape.Op[*int]{
				{Name: "dial", Apply: func(t *fuzztape.T, n *int) {
					if *n < len(combo) && t.IntN(16) == combo[*n] {
						*n++
						stage = max(stage, *n)
						t.Feature("stage", uint64(*n))
					}
				}},
			},
			MaxOps: 12,
		}.Run(t, 2000)
		fmt.Println("stage 7 reached:", stage >= 7)
	}, "-fuzztape.seed=6")
	// Output: stage 7 reached: true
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
	"ExecTest":  ExampleMachine_ExecTest,
	"Feature":   ExampleT_Feature,
	"Health":    ExampleHealth,
	"OmitState": ExampleT_OmitState,
	"OnExec":    ExampleMachine_OnExec,
	"State":     ExampleRecord_State,
	"Target":    ExampleT_Target,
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
