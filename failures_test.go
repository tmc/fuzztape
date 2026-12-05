package fuzztape

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// twoBugs fails two ways, each in about one case in ten: op a when it
// draws 0xff, op b when it draws 0xfe. If flaky is set, b fails only
// once in the process, and only after a has failed, so the second
// failure Run finds never recurs. If panics is set, a panics instead
// and b never fails, so a run has one failure, a panic.
func twoBugs(bubble, flaky, panics bool) Machine[*int] {
	var aFailed, bFailed bool
	return Machine[*int]{
		Name:   "FuzzTwoBugs",
		Bubble: bubble,
		Init:   func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			{Name: "a", Apply: func(t *T, _ *int) {
				if v := t.Byte(); v == 0xff {
					if panics {
						var empty []int
						_ = empty[v]
					}
					aFailed = true
					t.Fatalf("bug A: %d", v)
				}
			}},
			{Name: "b", Apply: func(t *T, _ *int) {
				if v := t.Byte(); v == 0xfe && !panics && (!flaky || aFailed && !bFailed) {
					bFailed = true
					t.Fatalf("bug B: %d", v)
				}
			}},
		},
	}
}

// TestRunReportsEachFailure checks that Run stops at its first failure
// by default, and that with -fuzztape.failures=all it keeps searching
// and reports, shrinks, and saves each distinct one once;
// that a second failure that never recurs is saved unshrunk and not
// reported as a failing case; and that a Bubble machine, or any machine
// under -test.failfast, stops at its first.
func TestRunReportsEachFailure(t *testing.T) {
	if name := os.Getenv("FUZZTAPE_MULTI"); os.Getenv("FUZZTAPE_CANARY") == "1" && name != "" {
		t.Chdir(t.TempDir())
		iters := 300
		if name == "failfast-long" {
			// Far more cases than the child's -test.timeout allows
			// unless Run stops at the first failure.
			iters = 1 << 30
		}
		m := twoBugs(name == "bubble", name == "flaky", name == "panic")
		if name == "unnamed" {
			m.Name = ""
		}
		m.Run(t, iters)
		return
	}
	tests := []struct {
		name   string
		args   []string
		shrunk int // inputs reported shrunk
		failed int // failing case subtests
		saved  int // distinct corpus files
		wants  []string
		once   []string // wanted exactly once
	}{
		{"plain", []string{"-fuzztape.failures=all"}, 2, 2, 2, []string{"bug A", "bug B", "fails differently from the 1 failure(s) before it",
			"not reported again", "2 distinct failure(s), each shrunk above"}, nil},
		{"flaky", []string{"-fuzztape.failures=all"}, 1, 1, 2, []string{"bug A", "fails differently from the 1 failure(s) before it",
			"bug B: 254) but passed when replayed under it",
			"did not reproduce in 4 replays", "failing input, not shrunk",
			"2 distinct failure(s), each shrunk above"}, nil},
		{"bubble", []string{"-fuzztape.failures=all"}, 1, 1, 1, nil, nil},
		// The first panic is found under the test, with its stack
		// reported, and the rest outside it; they are one failure.
		{"panic", []string{"-fuzztape.failures=all"}, 1, 1, 1, []string{"a panicked", "not reported again",
			"1 distinct failure(s), each shrunk above"}, nil},
		{"default", nil, 1, 1, 1, nil, nil},
		{"first", []string{"-fuzztape.failures=first"}, 1, 1, 1, nil, nil},
		{"failfast", []string{"-fuzztape.failures=all", "-test.failfast"}, 1, 1, 1, nil, nil},
		{"unnamed", []string{"-fuzztape.failures=all"}, 2, 2, 2,
			[]string{"testdata/fuzz/TestRunReportsEachFailure/"}, nil},
		// A search that went on would take half the 60s timeout.
		{"failfast-long", []string{"-fuzztape.failures=all", "-test.failfast", "-test.timeout=60s"}, 1, 1, 1, nil, nil},
	}
	failedCase := regexp.MustCompile(`(?m)^    --- FAIL: TestRunReportsEachFailure/case\d+`)
	saved := regexp.MustCompile(`saved failing input to (\S+)`)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// The seed is pinned: which bug a case hits first, and
			// whether the flaky bug fires after the common one, are
			// up to the inputs.
			cmd := exec.Command(os.Args[0], append([]string{"-test.run", "^TestRunReportsEachFailure$", "-test.v", "-fuzztape.seed=name"}, tt.args...)...)
			cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_MULTI="+tt.name)
			start := time.Now()
			b, err := cmd.CombinedOutput()
			out := string(b)
			if err == nil {
				t.Fatalf("child passed; output:\n%s", out)
			}
			if d := time.Since(start); d > 15*time.Second {
				t.Errorf("child ran %v; want it to stop at its first failure", d.Round(time.Second))
			}
			if n := strings.Count(out, "shrunk failing input"); n != tt.shrunk {
				t.Errorf("%d inputs shrunk, want %d; output:\n%s", n, tt.shrunk, out)
			}
			if n := len(failedCase.FindAllString(out, -1)); n != tt.failed {
				t.Errorf("%d failing cases reported, want %d; output:\n%s", n, tt.failed, out)
			}
			paths := map[string]bool{}
			for _, m := range saved.FindAllStringSubmatch(out, -1) {
				paths[m[1]] = true
			}
			if len(paths) != tt.saved {
				t.Errorf("saved %d distinct corpus files, want %d; output:\n%s", len(paths), tt.saved, out)
			}
			wantAll(t, out, tt.wants...)
			for _, w := range tt.once {
				if n := strings.Count(out, w); n != 1 {
					t.Errorf("%q appears %d times, want once; output:\n%s", w, n, out)
				}
			}
		})
	}
}

// TestRunSearchDeadline checks that the search for more failures stops
// halfway to the test's deadline. Every case takes 20ms and nearly all
// fail the same way, so searching all 10000 would outlast the child's
// 6s -timeout.
func TestRunSearchDeadline(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" && os.Getenv("FUZZTAPE_SLOW_SEARCH") == "1" {
		t.Chdir(t.TempDir())
		Machine[*int]{
			Init: func(*T) *int { time.Sleep(20 * time.Millisecond); return new(int) },
			Ops: []Op[*int]{{Name: "a", Apply: func(t *T, _ *int) {
				if v := t.Byte(); v >= 0x80 {
					t.Fatalf("high byte %d", v)
				}
			}}},
		}.Run(t, 10000)
		return
	}
	if testing.Short() {
		t.Skip("runs a child for several seconds")
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestRunSearchDeadline$", "-test.timeout", "6s", "-fuzztape.failures=all")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_SLOW_SEARCH=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("child passed; want the planted failure. output:\n%s", out)
	}
	if strings.Contains(out, "test timed out") {
		t.Fatalf("child was killed by -test.timeout while searching. output:\n%s", out)
	}
	wantAll(t, out, "shrunk failing input", "1 distinct failure(s), each shrunk above")
}

func TestFailuresValue(t *testing.T) {
	tests := []struct {
		arg     string
		all     bool
		wantErr bool
	}{
		{"first", false, false},
		{"all", true, false},
		{"", false, true},
		{"2", false, true},
	}
	for _, tt := range tests {
		var v failuresValue
		err := v.Set(tt.arg)
		if (err != nil) != tt.wantErr || v.all != tt.all {
			t.Errorf("Set(%q): all = %v, error %v; want all = %v, error %v", tt.arg, v.all, err, tt.all, tt.wantErr)
		}
		if err == nil && v.String() != tt.arg {
			t.Errorf("String() = %q after Set(%q)", v.String(), tt.arg)
		}
	}
	if v := new(failuresValue); v.String() != "first" {
		t.Errorf("zero value String() = %q, want first", v.String())
	}
}
