package fuzztape

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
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
			"not reported again", "2 distinct failure signature(s) across"}, nil},
		{"flaky", []string{"-fuzztape.failures=all"}, 1, 1, 2, []string{"bug A", "fails differently from the 1 failure(s) before it",
			"bug B: 254) but passed when replayed under it",
			"did not reproduce in 4 replays", "failing input, not shrunk",
			"2 distinct failure signature(s) across"}, nil},
		{"bubble", []string{"-fuzztape.failures=all"}, 1, 1, 1, nil, nil},
		// The first panic is found under the test, with its stack
		// reported, and the rest outside it; they are one failure.
		{"panic", []string{"-fuzztape.failures=all"}, 1, 1, 1, []string{"a panicked", "not reported again",
			"1 distinct failure signature(s) across"}, nil},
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

// TestReportFlakyFailure checks that a failure that does not recur when
// Run replays it for the draws report is still reported as found.
func TestReportFlakyFailure(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.ndjson")
	cmd := exec.Command(os.Args[0], "-test.run", "^TestRunReportsEachFailure$", "-fuzztape.seed=name", "-fuzztape.failures=all", "-fuzztape.report="+report)
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_MULTI=flaky")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	var found bool
	for _, m := range readReport(t, report) {
		rec := asFailure(t, m)
		if strings.HasPrefix(rec.Message, "bug B") {
			found = true
			if rec.Source != "search" || rec.Phase != PhaseApply || rec.Message != "bug B: 254" {
				t.Errorf("flaky failure record source, phase, message = %q, %q, %q; want search, apply, bug B: 254", rec.Source, rec.Phase, rec.Message)
			}
		}
	}
	if !found {
		t.Errorf("no record of the flaky failure in %s", report)
	}
}

// TestRunAllKeepsName checks that with -fuzztape.failures=all, the cases
// Run tries after its first failure see the name of the test in
// T.Name, as the cases before it do.
func TestRunAllKeepsName(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" && os.Getenv("FUZZTAPE_ALL_NAME") == "1" {
		t.Chdir(t.TempDir())
		m := Machine[int]{
			Init: func(*T) int { return 0 },
			Ops: []Op[int]{{Name: "a", Apply: func(t *T, _ int) {
				if t.Name() == "" {
					t.Fatalf("T.Name is empty")
				}
				if t.Byte() == 0xff {
					t.Fatalf("bug A")
				}
			}}},
		}
		m.Run(t, 300)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestRunAllKeepsName$", "-test.v", "-fuzztape.seed=name", "-fuzztape.failures=all")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_ALL_NAME=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("child passed; output:\n%s", out)
	}
	wantAll(t, out, "bug A", "1 distinct failure signature(s) across")
	wantNone(t, out, "T.Name is empty")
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
	wantAll(t, out, "shrunk failing input", "1 distinct failure signature(s) across")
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

type ledgerState struct {
	balance   int
	multiline bool
	calls     *atomic.Int64
}

func (s *ledgerState) String() string {
	if s == nil {
		return "<nil ledger>"
	}
	if s.calls != nil {
		s.calls.Add(1)
	}
	if s.multiline {
		return fmt.Sprintf("balance=%d\noverdrawn=%v", s.balance, s.balance < 0)
	}
	return fmt.Sprintf("balance=%d", s.balance)
}

type panickingState struct{}

func (p *panickingState) String() string {
	panic("boom in String")
}

// TestShrunkStatePrinting verifies that:
//  1. A Machine[S] whose S implements String() prints each post-op state in the
//     shrunk op sequence (single-line and multi-line).
//  2. String() is called zero times during passing search iterations and during
//     shrinking — ONLY during the final shrunk failure report replay.
//  3. Nil/zero or panicking String() methods never panic the report.
func TestShrunkStatePrinting(t *testing.T) {
	if mode := os.Getenv("FUZZTAPE_STATE_MODE"); os.Getenv("FUZZTAPE_CANARY") == "1" && mode != "" {
		t.Chdir(t.TempDir())
		var calls atomic.Int64
		m := Machine[*ledgerState]{
			Name:   "FuzzLedger",
			MaxOps: 8,
			Init: func(*T) *ledgerState {
				return &ledgerState{multiline: mode == "multiline", calls: &calls}
			},
			Ops: []Op[*ledgerState]{
				NewRecordedOp("deposit", IntRange(1, 20), strconv.Itoa, func(_ *T, s *ledgerState, v int) {
					s.balance += v
				}),
				NewRecordedOp("withdraw", IntRange(1, 20), strconv.Itoa, func(_ *T, s *ledgerState, v int) {
					s.balance -= v
				}),
			},
			Check: func(t *T, s *ledgerState) {
				if mode != "pass" && s.balance < 0 {
					t.Fatalf("balance negative: %d", s.balance)
				}
			},
		}
		m.Run(t, 50)
		t.Logf("STRING_CALLS=%d", calls.Load())
		return
	}

	t.Run("zero-calls-on-pass", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestShrunkStatePrinting$", "-fuzztape.seed=1")
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_STATE_MODE=pass")
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err != nil {
			t.Fatalf("expected passing run, got err=%v; output:\n%s", err, out)
		}
		wantAll(t, out, "STRING_CALLS=0")
	})

	t.Run("single-line-and-only-on-report", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestShrunkStatePrinting$", "-fuzztape.seed=1")
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_STATE_MODE=fail")
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err == nil {
			t.Fatalf("expected failing run; output:\n%s", out)
		}
		// Must shrink to 1 op (withdraw(1) => balance=-1) and call String() exactly once.
		wantAll(t, out,
			"fuzztape: op sequence (1 ops):",
			"0: withdraw(1) => balance=-1",
			"STRING_CALLS=1",
		)
	})

	t.Run("multi-line", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestShrunkStatePrinting$", "-fuzztape.seed=1")
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_STATE_MODE=multiline")
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err == nil {
			t.Fatalf("expected failing run; output:\n%s", out)
		}
		wantAll(t, out,
			"fuzztape: op sequence (1 ops):",
			"0: withdraw(1)",
			"=> balance=-1",
			"overdrawn=true",
			"STRING_CALLS=1",
		)
	})

	t.Run("nil-and-panicking-state", func(t *testing.T) {
		if got := safeFormatState(nil); got != "<nil>" {
			t.Errorf("safeFormatState(nil) = %q, want <nil>", got)
		}
		var nilLedger *ledgerState
		if got := safeFormatState(nilLedger); got != "<nil ledger>" {
			t.Errorf("safeFormatState(nil *ledgerState) = %q, want <nil ledger>", got)
		}
		got := safeFormatState(&panickingState{})
		if !strings.Contains(got, "boom in String") {
			t.Errorf("safeFormatState(&panickingState{}) = %q, want panic detail without crashing", got)
		}
	})
}

// TestRunReportsPanicGroupingAndSummary verifies:
//  1. Two panics with different messages at the same site (e.g. index out of
//     range [-1] vs [7]) collapse into 1 signature with hits >= 2.
//  2. Panics at different sites stay separate.
//  3. Panics at the same site with different panic types stay separate.
//  4. The compact -fuzztape.failures=all summary table prints hit counts,
//     file:line, phase, shrunk op count, and working -fuzztape.replay=ft1_... tokens.
func TestRunReportsPanicGroupingAndSummary(t *testing.T) {
	if mode := os.Getenv("FUZZTAPE_PANIC_GROUP"); os.Getenv("FUZZTAPE_CANARY") == "1" && mode != "" {
		t.Chdir(t.TempDir())
		panicAtOneSite := func(v any) {
			panic(v)
		}
		switch mode {
		case "same-site-bounds":
			m := Machine[*int]{
				Name:   "FuzzSameSiteBounds",
				MaxOps: 4,
				Init:   func(*T) *int { return new(int) },
				Ops: []Op[*int]{
					NewRecordedOp("idx", IntRange(-3, 9), strconv.Itoa, func(_ *T, _ *int, v int) {
						s := []int{10, 20, 30}
						if v < 0 || v >= len(s) {
							_ = s[v] // single panic site, varying index values
						}
					}),
				},
			}
			m.Run(t, 40)
		case "diff-type-same-site":
			m := Machine[*int]{
				Name:   "FuzzDiffTypeSameSite",
				MaxOps: 4,
				Init:   func(*T) *int { return new(int) },
				Ops: []Op[*int]{
					{Name: "strPanic", Apply: func(t *T, _ *int) {
						if t.Byte() >= 0x80 {
							panicAtOneSite("string panic")
						}
					}},
					{Name: "intPanic", Apply: func(t *T, _ *int) {
						if t.Byte() >= 0x80 {
							panicAtOneSite(42)
						}
					}},
				},
			}
			m.Run(t, 60)
		case "diff-sites":
			m := Machine[*int]{
				Name:   "FuzzDiffSites",
				MaxOps: 4,
				Init:   func(*T) *int { return new(int) },
				Ops: []Op[*int]{
					{Name: "siteA", Apply: func(t *T, _ *int) {
						if v := int(t.Byte()); v >= 0x80 {
							var s []int
							_ = s[v] // site A
						}
					}},
					{Name: "siteB", Apply: func(t *T, _ *int) {
						if v := int(t.Byte()); v >= 0x80 {
							var s []int
							_ = s[v] // site B
						}
					}},
				},
			}
			m.Run(t, 60)
		}
		return
	}

	t.Run("same-site-bounds-collapse", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestRunReportsPanicGroupingAndSummary$",
			"-fuzztape.seed=1", "-fuzztape.failures=all")
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_PANIC_GROUP=same-site-bounds")
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err == nil {
			t.Fatalf("expected failure; output:\n%s", out)
		}
		wantAll(t, out,
			"fuzztape: 1 distinct failure signature(s) across",
			"failures_test.go:",
			"(apply)",
		)
		// Build flags such as -race or -tags come between "go test" and
		// the package, so the replay command is matched around them.
		reReplay := regexp.MustCompile(`shrunk: 1 ops  replay: go test (?:.* )?github\.com/tmc/fuzztape -run '\^TestRunReportsPanicGroupingAndSummary\$' -fuzztape\.replay=ft1_`)
		if !reReplay.MatchString(out) {
			t.Errorf("child output missing replay command matching %s; output:\n%s", reReplay, out)
		}
		// Verify hit count is >= 2.
		reHits := regexp.MustCompile(`\[1\] (\d+) hits  failures_test\.go:\d+  \(apply\)`)
		m := reHits.FindStringSubmatch(out)
		if len(m) != 2 {
			t.Fatalf("summary missing [1] N hits line; output:\n%s", out)
		}
		hits, _ := strconv.Atoi(m[1])
		if hits < 2 {
			t.Errorf("hits = %d, want >= 2; output:\n%s", hits, out)
		}
		// Extract replay token from summary and verify it actually replays the failure.
		reTok := regexp.MustCompile(`shrunk: 1 ops  replay: .*?-fuzztape\.replay=(ft1_[A-Za-z0-9_-]+)`)
		tm := reTok.FindStringSubmatch(out)
		if len(tm) != 2 {
			t.Fatalf("summary missing replay token; output:\n%s", out)
		}
		rcmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestRunReportsPanicGroupingAndSummary$",
			"-fuzztape.replay="+tm[1])
		rcmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_PANIC_GROUP=same-site-bounds")
		rb, rerr := rcmd.CombinedOutput()
		if rerr == nil {
			t.Fatalf("replay with summary token %s passed; want failure; output:\n%s", tm[1], string(rb))
		}
		wantAll(t, string(rb), "index out of range")
	})

	t.Run("diff-type-same-site-separate", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestRunReportsPanicGroupingAndSummary$",
			"-fuzztape.seed=1", "-fuzztape.failures=all")
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_PANIC_GROUP=diff-type-same-site")
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err == nil {
			t.Fatalf("expected failure; output:\n%s", out)
		}
		wantAll(t, out,
			"fuzztape: 2 distinct failure signature(s) across",
			"[1] ",
			"[2] ",
		)
	})

	t.Run("diff-sites-separate", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^TestRunReportsPanicGroupingAndSummary$",
			"-fuzztape.seed=1", "-fuzztape.failures=all")
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_PANIC_GROUP=diff-sites")
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err == nil {
			t.Fatalf("expected failure; output:\n%s", out)
		}
		wantAll(t, out,
			"fuzztape: 2 distinct failure signature(s) across",
			"[1] ",
			"[2] ",
		)
	})
}
