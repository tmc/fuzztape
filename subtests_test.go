package fuzztape

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// subtestsChild runs the test named run in a child process with mode in
// FUZZTAPE_SUBTESTS and returns its -test.v output.
func subtestsChild(t *testing.T, run, mode string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^" + run + "$", "-test.v", "-fuzztape.seed=7"}, args...)...)
	cmd.Env = append(os.Environ(), "FUZZTAPE_SUBTESTS="+mode)
	b, err := cmd.CombinedOutput()
	return string(b), err
}

// TestRunCaseSubtests checks that passing cases run without caseNNNN
// subtests and print almost nothing under -v, and that
// -fuzztape.subtests and a subtest pattern in -test.run bring them back.
func TestRunCaseSubtests(t *testing.T) {
	if os.Getenv("FUZZTAPE_SUBTESTS") == "pass" {
		Machine[*int]{
			Init:   func(*T) *int { return new(int) },
			Ops:    []Op[*int]{{Name: "inc", Apply: func(t *T, n *int) { *n += t.IntN(10) }}},
			MaxOps: 2,
		}.Run(t, 50)
		return
	}
	for _, tt := range []struct {
		name     string
		run      string
		args     []string
		subtests bool
	}{
		{"default", "TestRunCaseSubtests", nil, false},
		{"flag", "TestRunCaseSubtests", []string{"-fuzztape.subtests"}, true},
		{"pattern", "TestRunCaseSubtests/case000.", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := subtestsChild(t, tt.run, "pass", tt.args...)
			if err != nil {
				t.Fatalf("child failed: %v\n%s", err, out)
			}
			if got := strings.Contains(out, "TestRunCaseSubtests/case0000"); got != tt.subtests {
				t.Errorf("case subtests = %v, want %v; output:\n%s", got, tt.subtests, out)
			}
			if lines := strings.Count(out, "\n"); !tt.subtests && lines > 10 {
				t.Errorf("a passing 50-case Run printed %d lines under -v, want at most 10:\n%s", lines, out)
			}
		})
	}
}

// TestRunFailureReport checks that a failing case run without a subtest
// is reported as fully as one run in a subtest: from the op's own
// file:line, with every Errorf and Logf, and with a panic's stack.
func TestRunFailureReport(t *testing.T) {
	switch mode := os.Getenv("FUZZTAPE_SUBTESTS"); mode {
	case "errorf", "panic":
		t.Chdir(t.TempDir())
		Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{{Name: "probe", Apply: func(t *T, _ *int) {
				b := t.Byte()
				if b <= 200 {
					return
				}
				t.Logf("probe-log b=%d", b)
				if mode == "panic" {
					panic("probe panic")
				}
				t.Errorf("first errorf b=%d", b)
				t.Errorf("second errorf")
			}}},
			MaxOps: 1,
		}.Run(t, 100)
		return
	}
	for _, tt := range []struct {
		mode  string
		wants []string
	}{
		{"errorf", []string{`subtests_test\.go:\d+: probe-log b=\d+`, `subtests_test\.go:\d+: first errorf b=\d+`, `subtests_test\.go:\d+: second errorf`}},
		{"panic", []string{`probe panic`, `goroutine \d+ \[running\]`, `subtests_test\.go:\d+`}},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			out, err := subtestsChild(t, "TestRunFailureReport", tt.mode)
			if err == nil {
				t.Fatalf("child passed; output:\n%s", out)
			}
			// The first report is the case's, before shrinking.
			first, _, _ := strings.Cut(out, "fuzztape: shrunk failing input")
			for _, want := range tt.wants {
				if !regexp.MustCompile(want).MatchString(first) {
					t.Errorf("first report does not match %q; output:\n%s", want, out)
				}
			}
		})
	}
}

// TestRunOuterSkip checks that an op calling t.Skip on the test's own
// *testing.T fails the test rather than skipping it, and so the Run.
func TestRunOuterSkip(t *testing.T) {
	if os.Getenv("FUZZTAPE_SUBTESTS") == "skip" {
		Machine[*int]{
			Init:   func(*T) *int { return new(int) },
			Ops:    []Op[*int]{{Name: "skip", Apply: func(*T, *int) { t.Skip("skipping the outer test") }}},
			MaxOps: 1,
		}.Run(t, 10)
		return
	}
	out, err := subtestsChild(t, "TestRunOuterSkip", "skip")
	if err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	wantAll(t, out, "--- FAIL: TestRunOuterSkip", "ended the test from inside the machine")
}
