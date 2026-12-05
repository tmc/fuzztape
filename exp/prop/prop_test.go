package prop

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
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

// TestShortScaling checks how -short cuts a Run's case count: to a
// fifth above 50 cases, never below the floor of 20, and not at all at
// 50 or fewer.
func TestShortScaling(t *testing.T) {
	if mode := os.Getenv("FUZZTAPE_SHORT"); mode != "" {
		t.Chdir(t.TempDir())
		iters, _ := strconv.Atoi(mode)
		var ran int
		Check(t, iters, func(t *fuzztape.T) {
			ran++
			_ = t.Byte()
		})
		t.Logf("SHORT_RAN=%d", ran)
		return
	}
	for _, tt := range []struct {
		iters     int
		wantScale bool
		wantRan   int
	}{
		{100, true, 20},
		{500, true, 100},
		{60, true, 20}, // 60/5 = 12, under the floor
		{50, false, 50},
	} {
		t.Run(strconv.Itoa(tt.iters), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestShortScaling$", "-test.v", "-test.short")
			cmd.Env = append(os.Environ(), "FUZZTAPE_SHORT="+strconv.Itoa(tt.iters))
			b, err := cmd.CombinedOutput()
			out := string(b)
			if err != nil {
				t.Fatalf("child failed: %v\n%s", err, out)
			}
			if got := strings.Contains(out, "-short: scaling"); got != tt.wantScale {
				t.Errorf("scaled = %v, want %v; output:\n%s", got, tt.wantScale, out)
			}
			if want := fmt.Sprintf("SHORT_RAN=%d\n", tt.wantRan); !strings.Contains(out, want) {
				t.Errorf("output missing %q; output:\n%s", want, out)
			}
		})
	}
}

func wantAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("child output missing %q; output:\n%s", want, out)
		}
	}
}
