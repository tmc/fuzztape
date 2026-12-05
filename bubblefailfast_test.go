package fuzztape

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// TestBubbleFailfast runs failing Bubble machines under -test.failfast,
// which makes every t.Run after the first failure return without running
// its function. Shrinking and the draws report must not depend on
// subtests, or under -failfast the failure looks as if it did not
// reproduce and draws reports no ops.
func TestBubbleFailfast(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		switch os.Getenv("FUZZTAPE_FAILFAST") {
		case "leak":
			leaker.Run(t, 200)
		case "sleep":
			bubbleCases()[0].m.Run(t, 200)
		default:
			t.Skip("child only")
		}
		return
	}
	for _, kind := range []string{"leak", "sleep"} {
		t.Run(kind, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run", "^TestBubbleFailfast$", "-test.v", "-test.failfast")
			cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_FAILFAST="+kind)
			b, err := cmd.CombinedOutput()
			out := string(b)
			if err == nil {
				t.Fatalf("planted failure not found; output:\n%s", out)
			}
			if strings.Contains(out, "did not reproduce") || strings.Contains(out, "reporting the input unshrunk") {
				t.Errorf("shrink did not see the failure reproduce under -failfast; output:\n%s", out)
			}
			if !strings.Contains(out, "shrunk failing input") {
				t.Errorf("input not shrunk under -failfast; output:\n%s", out)
			}
			if m := regexp.MustCompile(`fuzztape: draws \((\d+) ops`).FindStringSubmatch(out); m == nil || m[1] == "0" {
				t.Errorf("draws reported %v under -failfast; want some ops; output:\n%s", m, out)
			}
		})
	}
}
