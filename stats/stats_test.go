package stats_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/stats"
)

func TestWrap(t *testing.T) {
	ops := []fuzztape.Op[*int]{
		{Name: "inc", Apply: func(t *fuzztape.T, n *int) { *n++ }},
		{Name: "full", Apply: func(t *fuzztape.T, n *int) { t.Rejectf("full") }},
		{Name: "gated", When: func(*int) bool { return false },
			Apply: func(t *fuzztape.T, n *int) {}},
	}
	wrapped, report := stats.Wrap(ops)
	m := fuzztape.Machine[*int]{
		Init: func(t *fuzztape.T) *int { return new(int) },
		Ops:  wrapped,
		// full and gated never apply by design: they are what Missing
		// must report. Run's own check reports them too.
		Health: fuzztape.Health{AllowUnapplied: []string{"full", "gated"}},
	}
	m.Run(t, 30)

	missing := report.Missing()
	if len(missing) != 2 {
		t.Fatalf("Missing() = %v, want [full gated]", missing)
	}
	for _, want := range []string{"full", "gated"} {
		found := false
		for _, name := range missing {
			if name == want {
				found = true
			}
		}
		if !found {
			t.Errorf("Missing() = %v, does not include %q", missing, want)
		}
	}
	s := report.String()
	if !strings.Contains(s, "inc:") || !strings.Contains(s, "gated:0/0") {
		t.Errorf("String() = %q", s)
	}
	if strings.Contains(s, "full:0/0") {
		t.Errorf("String() = %q; rejections of %q not counted", s, "full")
	}
	report.Log(t)
}

func TestReportLogWithFuzztapeT(t *testing.T) {
	ops := []fuzztape.Op[*int]{
		{Name: "inc", Apply: func(t *fuzztape.T, n *int) { *n++ }},
	}
	wrapped, report := stats.Wrap(ops)
	logged := false
	m := fuzztape.Machine[*int]{
		Init: func(ft *fuzztape.T) *int {
			ft.Cleanup(func() {
				report.Log(ft)
				logged = true
			})
			return new(int)
		},
		Ops: wrapped,
	}
	m.Run(t, 5)
	if !logged {
		t.Fatal("Cleanup did not run report.Log(*fuzztape.T)")
	}
}

// TestWrapPreservesEncoding pins that wrapping does not change how the
// tape decodes: the wrapped and unwrapped machines apply the same
// sequence for the same input.
func TestWrapPreservesEncoding(t *testing.T) {
	build := func(ops []fuzztape.Op[*int]) fuzztape.Machine[*int] {
		return fuzztape.Machine[*int]{
			Init: func(t *fuzztape.T) *int { return new(int) },
			Ops:  ops,
		}
	}
	ops := []fuzztape.Op[*int]{
		{Name: "a", Weight: 2, Apply: func(t *fuzztape.T, n *int) { *n += t.IntN(10) }},
		{Name: "b", Apply: func(t *fuzztape.T, n *int) { *n *= 2 }},
	}
	wrapped, _ := stats.Wrap(ops)
	data := []byte{4, 9, 9, 9, 9, 9, 9, 9, 9, 4, 1, 0, 2, 3}
	plain := build(ops).Exec(data).Splits
	instr := build(wrapped).Exec(data).Splits
	if len(plain) != len(instr) {
		t.Fatalf("splits diverge: %v vs %v", plain, instr)
	}
	for i := range plain {
		if plain[i] != instr[i] {
			t.Fatalf("splits diverge: %v vs %v", plain, instr)
		}
	}
}

var errFull = errString("full")

type errString string

func (e errString) Error() string { return string(e) }

// logger records Logf lines and Helper calls. Its Logf reads the report
// it is logging, which deadlocks if Log holds the report's lock.
type logger struct {
	r       *stats.Report
	lines   []string
	helpers int
}

func (l *logger) Helper() { l.helpers++ }
func (l *logger) Logf(format string, args ...any) {
	_ = l.r.String()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func TestLogHelperAndLock(t *testing.T) {
	ops, r := stats.Wrap([]fuzztape.Op[*int]{{Name: "inc", Apply: func(t *fuzztape.T, n *int) { *n++ }}})
	_ = ops
	l := &logger{r: r}
	done := make(chan struct{})
	go func() { r.Log(l); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Log deadlocked: it holds the report's lock while calling Logf")
	}
	if l.helpers == 0 {
		t.Error("Log did not call Helper")
	}
	if len(l.lines) != 1 || !strings.Contains(l.lines[0], "NEVER APPLIED") {
		t.Errorf("lines = %q, want one line flagging inc as never applied", l.lines)
	}
}

// checker records Logf and Errorf calls.
type checker struct{ logs, errs []string }

func (c *checker) Logf(format string, args ...any) {
	c.logs = append(c.logs, fmt.Sprintf(format, args...))
}
func (c *checker) Errorf(format string, args ...any) {
	c.errs = append(c.errs, fmt.Sprintf(format, args...))
}

func TestCheck(t *testing.T) {
	ops, r := stats.Wrap([]fuzztape.Op[*int]{
		{Name: "inc", Apply: func(t *fuzztape.T, n *int) { *n++ }},
		{Name: "full", Apply: func(t *fuzztape.T, n *int) { t.Rejectf("full") }},
	})
	m := fuzztape.Machine[*int]{Init: func(*fuzztape.T) *int { return new(int) }, Ops: ops}
	for b := range 4 {
		m.Exec([]byte{byte(b), byte(b)})
	}
	var c checker
	r.Check(&c)
	if len(c.logs) != 2 {
		t.Errorf("Check logged %d lines, want one per op: %q", len(c.logs), c.logs)
	}
	if len(c.errs) != 1 || c.errs[0] != "stats: ops never applied: full" {
		t.Errorf("Check errors = %q, want one naming full", c.errs)
	}
}
