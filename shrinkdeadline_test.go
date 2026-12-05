package fuzztape

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestShrinkDeadline runs a machine whose every execution takes real
// time under a short -test.timeout. Shrinking it to the end would take
// far longer than the timeout; the shrink must stop at its deadline and
// still report and save the failing input, rather than be killed by the
// timeout with nothing reported.
func TestShrinkDeadline(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		if os.Getenv("FUZZTAPE_SLOW_SHRINK") != "1" {
			t.Skip("child only")
		}
		m := Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{{Name: "slow", Apply: func(t *T, n *int) {
				time.Sleep(50 * time.Millisecond)
				*n += 1 + t.IntN(4)
			}}},
			Check: func(t *T, n *int) {
				if *n >= 40 {
					t.Fatalf("n = %d", *n)
				}
			},
		}
		m.Run(t, 10)
		return
	}
	if testing.Short() {
		t.Skip("runs a child for several seconds")
	}
	start := time.Now()
	// Each failing execution applies about 16 ops of 50ms, so the
	// hundreds of attempts a full shrink makes take minutes, while the
	// deadline stops it about halfway to the 10s timeout.
	cmd := exec.Command(os.Args[0], "-test.run", "^TestShrinkDeadline$", "-test.v", "-test.timeout", "10s", "-fuzztape.seed", "1")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_SLOW_SHRINK=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("child passed; want the planted failure. output:\n%s", out)
	}
	if strings.Contains(out, "test timed out") {
		t.Fatalf("child was killed by -test.timeout while shrinking. output:\n%s", out)
	}
	wantAll(t, out, "shrinking stopped at its deadline", "shrunk failing input", "n = ")
	t.Logf("child ran %v", time.Since(start).Round(time.Millisecond))
}
