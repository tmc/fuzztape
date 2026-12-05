package prop

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/tmc/fuzztape"
)

// TestCheck checks that a failing property is found, reported, and saved
// under the test's default corpus directory.
func TestCheck(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		t.Run("sub", func(t *testing.T) {
			Check(t, 100, func(t *fuzztape.T) {
				if b := t.Byte(); b > 200 {
					t.Fatalf("byte %d > 200", b)
				}
			})
		})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCheck$", "-test.v")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	wantAll(t, out, "byte 201 > 200", "saved failing input to testdata/fuzz/TestCheck%2Fsub/")
}

func wantAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("child output missing %q; output:\n%s", want, out)
		}
	}
}
