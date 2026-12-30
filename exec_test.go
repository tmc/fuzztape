package fuzztape

import (
	"bytes"
	"math/rand"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestMachineExecRecordsRenderedArgs(t *testing.T) {
	type state struct{ values []int }
	m := Machine[*state]{
		Init: func(*T) *state { return new(state) },
		Ops: []Op[*state]{
			NewRecordedOp("set", func(t *Tape) int { return int(t.Byte()) }, func(v int) string {
				return "value=" + strconv.Itoa(v)
			}, func(_ *T, s *state, v int) {
				s.values = append(s.values, v)
			}),
		},
		MaxOps: 2,
	}
	got := m.Exec([]byte{0, 7, 0, 9})
	if got.Failure != nil {
		t.Fatalf("Exec failed: %+v", got.Failure)
	}
	if len(got.Records) != 2 {
		t.Fatalf("Exec records = %d, want 2", len(got.Records))
	}
	for i, want := range []Record{
		{Name: "set", Args: "value=7", Outcome: Applied},
		{Name: "set", Args: "value=9", Outcome: Applied},
	} {
		if got.Records[i] != want {
			t.Errorf("record %d = %+v, want %+v", i, got.Records[i], want)
		}
	}
}

// execWithoutTesting calls Exec without constructing or accepting a testing.T.
func execWithoutTesting() Result {
	m := Machine[int]{
		Init: func(*T) int { return 0 },
		Ops: []Op[int]{
			{Name: "step", Apply: func(_ *T, s int) { s++ }},
		},
		MaxOps: 1,
	}
	return m.Exec([]byte{0})
}

func TestMachineExecWithoutTestingT(t *testing.T) {
	got := execWithoutTesting()
	if got.Failure != nil {
		t.Fatalf("Exec failed: %+v", got.Failure)
	}
	if len(got.Records) != 1 || got.Records[0].Name != "step" {
		t.Fatalf("Exec records = %+v, want one step", got.Records)
	}
}

func TestMachineExecAttribution(t *testing.T) {
	t.Run("apply", func(t *testing.T) {
		m := Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "fail", Apply: func(t *T, s *int) {
					*s++
					if *s == 1 {
						t.Errorf("apply failure")
					}
				}},
			},
			MaxOps: 2,
		}
		got := m.Exec([]byte{0, 0})
		want := &Failure{Phase: PhaseApply, Op: 0, Message: "apply failure"}
		if !sameFailure(got.Failure, want) {
			t.Errorf("Exec failure = %+v, want %+v", got.Failure, want)
		}
		if len(got.Records) != 2 || got.Records[0].Outcome != Failed || got.Records[1].Outcome != Applied {
			t.Errorf("Exec records = %+v, want failed then applied", got.Records)
		}
	})

	t.Run("check", func(t *testing.T) {
		m := Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "step", Apply: func(_ *T, s *int) { *s++ }},
			},
			Check: func(t *T, s *int) {
				if *s == 2 {
					t.Fatalf("check failure")
				}
			},
			MaxOps: 2,
		}
		got := m.Exec([]byte{0, 0})
		want := &Failure{Phase: PhaseCheck, Op: 1, Message: "check failure"}
		if !sameFailure(got.Failure, want) {
			t.Errorf("Exec failure = %+v, want %+v", got.Failure, want)
		}
		if len(got.Records) != 2 || got.Records[1].Outcome != Applied {
			t.Errorf("Exec records = %+v, want two applied records", got.Records)
		}
	})

	t.Run("rejected", func(t *testing.T) {
		m := Machine[int]{
			Init: func(*T) int { return 0 },
			Ops: []Op[int]{
				{Name: "skip", Apply: func(t *T, _ int) { t.Rejectf("not now") }},
			},
			MaxOps: 1,
		}
		got := m.Exec([]byte{0})
		if got.Failure != nil {
			t.Errorf("Exec failure = %+v, want nil", got.Failure)
		}
		if len(got.Records) != 1 || got.Records[0].Outcome != Rejected {
			t.Errorf("Exec records = %+v, want one rejected record", got.Records)
		}
	})

	t.Run("init", func(t *testing.T) {
		m := Machine[int]{
			Init: func(t *T) int {
				t.Fatalf("init failure")
				return 0
			},
			Ops: []Op[int]{{Name: "step", Apply: func(*T, int) {}}},
		}
		got := m.Exec(nil)
		want := &Failure{Phase: PhaseInit, Op: -1, Message: "init failure"}
		if !sameFailure(got.Failure, want) {
			t.Errorf("Exec failure = %+v, want %+v", got.Failure, want)
		}
		if len(got.Records) != 0 {
			t.Errorf("Exec records = %+v, want none", got.Records)
		}
	})
}

// TestExecMatchesTestPath is the guard on the reason exec is shared: Exec and
// the test-driven path that Run and Fuzz use are one decoder, so an input
// must mean the same sequence however it is run. A second selection loop that
// drifted from this one would make every corpus seed and shrink result stop
// being portable between them, and nothing else here would notice.
func TestExecMatchesTestPath(t *testing.T) {
	type state struct{ n int }
	m := Machine[*state]{
		Init: func(*T) *state { return new(state) },
		Ops: []Op[*state]{
			{Name: "inc", Weight: 3, Apply: func(_ *T, s *state) { s.n++ }},
			{Name: "dec", Weight: 1, When: func(s *state) bool { return s.n > 0 },
				Apply: func(_ *T, s *state) { s.n-- }},
			{Name: "skip", Apply: func(t *T, _ *state) { t.Rejectf("never") }},
			NewRecordedOp("set", func(t *Tape) int { return t.IntN(10) },
				strconv.Itoa, func(_ *T, s *state, v int) { s.n = v }),
		},
		MaxOps: 12,
	}
	rng := rand.New(rand.NewSource(1))
	for i := range 200 {
		data := make([]byte, 1+rng.Intn(48))
		rng.Read(data)
		var want []string
		m.runOps(t, data, &want, nil, nil, nil)
		got := m.Exec(data)
		if got.Failure != nil {
			t.Fatalf("input %d (%x): Exec failed: %v", i, data, got.Failure)
		}
		if len(got.Records) != len(want) {
			t.Fatalf("input %d (%x): Exec %d records, test path %d ops\n%+v\n%v", i, data, len(got.Records), len(want), got.Records, want)
		}
		for j, r := range got.Records {
			if !strings.HasPrefix(want[j], r.Name) {
				t.Fatalf("input %d (%x): record %d = %q, test path = %q", i, data, j, r.Name, want[j])
			}
			if (r.Outcome == Rejected) != strings.Contains(want[j], "(rejected:") {
				t.Fatalf("input %d (%x): record %d outcome %v, test path = %q", i, data, j, r.Outcome, want[j])
			}
		}
	}
}

// TestExecTempDirRemoved proves Exec cleans up after T.TempDir, which outside
// a test has no testing.TB to remove it.
func TestExecTempDirRemoved(t *testing.T) {
	var dir string
	m := Machine[int]{
		Init: func(t *T) int {
			dir = t.TempDir()
			return 0
		},
		Ops:    []Op[int]{{Name: "step", Apply: func(*T, int) {}}},
		MaxOps: 1,
	}
	if got := m.Exec([]byte{0}); got.Failure != nil {
		t.Fatalf("Exec failed: %+v", got.Failure)
	}
	if dir == "" {
		t.Fatal("Exec gave no temp dir")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("temp dir %s still exists after Exec (err %v)", dir, err)
	}
}

// TestExecPanicIsAFailure proves a panicking op is reported as a failure
// rather than escaping Exec, as it is under a test.
func TestExecPanicIsAFailure(t *testing.T) {
	m := Machine[int]{
		Init:   func(*T) int { return 0 },
		Ops:    []Op[int]{{Name: "boom", Apply: func(*T, int) { panic("kaboom") }}},
		MaxOps: 1,
	}
	got := m.Exec([]byte{0})
	if got.Failure == nil || got.Failure.Phase != PhaseApply || got.Failure.Op != 0 {
		t.Fatalf("Exec failure = %+v, want an apply failure at op 0", got.Failure)
	}
	if !strings.Contains(got.Failure.Message, "kaboom") {
		t.Errorf("Exec failure message = %q, want it to name the panic", got.Failure.Message)
	}
	if len(got.Records) != 1 || got.Records[0].Outcome != Failed || got.Records[0].Reason != "panicked: kaboom" {
		t.Errorf("Exec records = %+v, want one panicked record", got.Records)
	}
}

// TestConcurrentErrorf reports from two goroutines joined inside one Apply.
// T.Errorf is the documented reporting route for a goroutine an op started,
// so two of them racing in execution.fail is a real use, not a misuse. Run
// this under -race; without the lock it reports a write/write race on
// execution.failed.
func TestConcurrentErrorf(t *testing.T) {
	m := Machine[int]{
		Init: func(*T) int { return 0 },
		Ops: []Op[int]{{
			Name: "report",
			Apply: func(ft *T, _ int) {
				var wg sync.WaitGroup
				for i := range 2 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						ft.Errorf("worker %d", i)
					}()
				}
				wg.Wait()
			},
		}},
		MaxOps: 1,
	}
	got := m.Exec([]byte{0})
	if got.Failure == nil {
		t.Fatal("Exec Failure = nil, want the first worker's report")
	}
	if got.Failure.Phase != PhaseApply {
		t.Errorf("Failure.Phase = %v, want %v", got.Failure.Phase, PhaseApply)
	}
	if got.Records[0].Outcome != Failed {
		t.Errorf("record Outcome = %v, want %v", got.Records[0].Outcome, Failed)
	}
}

// TestConcurrentTempDirCleanupAndErrorf exercises concurrent T.TempDir,
// T.Cleanup, and T.Errorf calls from worker goroutines while the op sequence
// advances and enters cleanup. Run under -race to verify synchronization of
// execReporter.dirs, T.cleanups, and execution phase/op state.
func TestConcurrentTempDirCleanupAndErrorf(t *testing.T) {
	var (
		mu       sync.Mutex
		dirs     []string
		cleanups int
	)
	m := Machine[*sync.WaitGroup]{
		Init: func(ft *T) *sync.WaitGroup {
			wg := new(sync.WaitGroup)
			ft.Cleanup(func() { wg.Wait() })
			return wg
		},
		Ops: []Op[*sync.WaitGroup]{{
			Name: "spawn",
			Apply: func(ft *T, wg *sync.WaitGroup) {
				for i := range 4 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						d := ft.TempDir()
						mu.Lock()
						dirs = append(dirs, d)
						mu.Unlock()
						ft.Cleanup(func() {
							mu.Lock()
							cleanups++
							mu.Unlock()
						})
						ft.Errorf("worker %d failed", i)
					}()
				}
			},
		}},
		MaxOps: 2,
	}
	got := m.Exec([]byte{0, 0})
	if got.Failure == nil {
		t.Fatal("Exec Failure = nil, want worker failure")
	}
	if cleanups != 8 {
		t.Errorf("cleanups ran %d times, want 8", cleanups)
	}
	if len(dirs) != 8 {
		t.Fatalf("created %d temp dirs, want 8", len(dirs))
	}
	for _, d := range dirs {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("temp dir %s still exists after Exec (err %v)", d, err)
		}
	}
}

// TestPrimaryFailureBeforeCleanup checks that a panic keeps the primary
// failure even though the cleanups report first. Cleanups run while the
// panic is still unwinding, so without the fix a cleanup's Errorf claims
// Result.Failure and the panic that caused it is lost.
func TestPrimaryFailureBeforeCleanup(t *testing.T) {
	machine := func(cleanup func(*T)) Machine[int] {
		return Machine[int]{
			Init: func(ft *T) int {
				if cleanup != nil {
					ft.Cleanup(func() { cleanup(ft) })
				}
				return 0
			},
			Ops:    []Op[int]{{Name: "boom", Apply: func(*T, int) { panic("op exploded") }}},
			MaxOps: 1,
		}
	}
	for _, tt := range []struct {
		name    string
		cleanup func(*T)
		want    Phase
	}{
		{"panic only", nil, PhaseApply},
		{"panic then reporting cleanup", func(ft *T) { ft.Errorf("cleanup noticed") }, PhaseApply},
		{"panic inside cleanup", func(ft *T) { panic("cleanup exploded") }, PhaseCleanup},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := machine(tt.cleanup).Exec([]byte{0})
			if got.Failure == nil {
				t.Fatal("Exec Failure = nil, want a failure")
			}
			if got.Failure.Phase != tt.want {
				t.Errorf("Failure.Phase = %v, want %v (message %q)",
					got.Failure.Phase, tt.want, got.Failure.Message)
			}
		})
	}
}

// sameFailure compares the reported parts of a failure. The identity
// fields shrinking uses are unexported and hold absolute paths, so a
// test cannot spell them; TestFailureIdentity covers those directly.
func sameFailure(got, want *Failure) bool {
	return got != nil && got.Phase == want.Phase && got.Op == want.Op && got.Message == want.Message
}

// TestFailureIdentity pins what shrinking treats as "the same failure".
// Values differ, format and site do not, so the two are one failure;
// a different format string, or the same format from another line, is
// a different one.
func TestFailureIdentity(t *testing.T) {
	report := func(m Machine[int]) *Failure { return m.Exec([]byte{0, 0, 0}).Failure }
	machine := func(apply func(t *T, s int)) Machine[int] {
		return Machine[int]{
			MaxOps: 1,
			Init:   func(t *T) int { return 0 },
			Ops:    []Op[int]{{Name: "op", Apply: apply}},
		}
	}
	// The same line and format, different values.
	countTo := func(n int) func(*T, int) {
		return func(t *T, s int) { t.Errorf("count is %d", n) }
	}
	a, b := report(machine(countTo(1))), report(machine(countTo(2)))
	if a.Message == b.Message {
		t.Fatal("the two failures should differ in message")
	}
	if !a.sameAs(b) {
		t.Errorf("same format and site should be one failure: %+v vs %+v", a, b)
	}
	// A different format from a different line.
	other := report(machine(func(t *T, s int) { t.Errorf("something else entirely") }))
	if a.sameAs(other) {
		t.Errorf("different format should be a different failure: %+v vs %+v", a, other)
	}
	if !a.sameAs(a) {
		t.Error("a failure should be itself")
	}
	var nilf *Failure
	if nilf.sameAs(a) || a.sameAs(nilf) {
		t.Error("no failure is not the same as a failure")
	}

	// Panics are reported through one format from one line in exec, so
	// the site must be where each was raised: two panics from different
	// lines are different failures, one line with different values is one.
	var m map[int]int
	var s []int
	nilMap := report(machine(func(t *T, n int) { m[n] = n }))
	index := report(machine(func(t *T, n int) { _ = s[n+3] }))
	panicWith := func(v int) func(*T, int) {
		return func(t *T, n int) { panic(v) }
	}
	p1, p2 := report(machine(panicWith(1))), report(machine(panicWith(2)))
	for _, f := range []*Failure{nilMap, index, p1, p2} {
		if f == nil || !strings.Contains(f.Message, "panicked") {
			t.Fatalf("every op should panic, got %+v", f)
		}
	}
	if nilMap.sameAs(index) {
		t.Errorf("panics from different lines should be different failures: %s vs %s", nilMap.site, index.site)
	}
	if !p1.sameAs(p2) {
		t.Errorf("panics from one line should be one failure: %s vs %s", p1.site, p2.site)
	}
	if !strings.Contains(index.site, "exec_test.go:") {
		t.Errorf("panic site should be in the op that panicked, got %s", index.site)
	}
}

// TestShrinkPreservesIdentity is the point of identity-preserving
// shrinking. The machine has two independent bugs at opposite ends of
// one value: a big value is one bug, a zero value is another. Value
// bisection walks bytes toward zero, so it runs straight from the first
// into the second. A shrinker that accepts any failure takes the trade
// and reports a bug the fuzzer never found, with the original left
// unreported; measured, the old oracle shrinks this input to [0] and
// reports "zero value" instead of "big value 255".
func TestShrinkPreservesIdentity(t *testing.T) {
	m := Machine[*int]{
		MaxOps: 1,
		Init:   func(t *T) *int { return new(int) },
		Ops:    []Op[*int]{{Name: "set", Apply: func(t *T, s *int) { *s = int(t.Tape.Byte()) }}},
		Check: func(t *T, s *int) {
			if *s > 100 {
				t.Errorf("big value %d", *s)
			}
			if *s == 0 {
				t.Errorf("zero value")
			}
		},
	}
	data := bytes.Repeat([]byte{0xff}, 32)
	want := m.Exec(data).Failure
	if want == nil || !strings.HasPrefix(want.Message, "big value") {
		t.Fatalf("the original input must hit the big-value bug, got %+v", want)
	}

	out, _ := m.shrink(t, data, nil, nil)
	got := m.Exec(out).Failure
	if got == nil {
		t.Fatal("shrink returned an input that does not fail")
	}
	// The assertion deliberately does not use sameAs. sameAs is the
	// function under test, so an oracle built from it weakens exactly
	// when the code does: gutting sameAs to compare only Phase leaves
	// this test passing on a shrink that crossed to "zero value". The
	// message prefix is an independent statement of which bug this is.
	if !strings.HasPrefix(got.Message, "big value") {
		t.Errorf("shrink crossed to a different bug: started at %q, ended at %q", want.Message, got.Message)
	}
	// It must still shrink. Preserving identity is worthless if it is
	// bought by refusing every reduction.
	if got.Message == want.Message {
		t.Errorf("shrink did not reduce the value at all: still %q", got.Message)
	}
}

func TestOutcomeString(t *testing.T) {
	for _, tc := range []struct {
		o    Outcome
		want string
	}{
		{Applied, "applied"},
		{Rejected, "rejected"},
		{Failed, "failed"},
		{Outcome(99), "Outcome(99)"},
	} {
		if got := tc.o.String(); got != tc.want {
			t.Errorf("Outcome(%d).String() = %q, want %q", tc.o, got, tc.want)
		}
	}
}

func TestExecValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    Machine[int]
		want string
	}{
		{
			name: "nil Init",
			m:    Machine[int]{Ops: []Op[int]{{Name: "step", Apply: func(*T, int) {}}}},
			want: "Init is nil",
		},
		{
			name: "no Ops",
			m:    Machine[int]{Init: func(*T) int { return 0 }},
			want: "no Ops",
		},
		{
			name: "nil Op.Apply named",
			m:    Machine[int]{Init: func(*T) int { return 0 }, Ops: []Op[int]{{Name: "broken"}}},
			want: `Op "broken" has nil Apply`,
		},
		{
			name: "nil Op.Apply unnamed",
			m:    Machine[int]{Init: func(*T) int { return 0 }, Ops: []Op[int]{{}}},
			want: "Op[0] has nil Apply",
		},
		{
			name: "Bubble",
			m:    Machine[int]{Bubble: true, Init: func(*T) int { return 0 }, Ops: []Op[int]{{Name: "step", Apply: func(*T, int) {}}}},
			want: "must run inside a synctest bubble",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.m.Exec([]byte{0})
			if res.Failure == nil {
				t.Fatalf("Exec Failure = nil, want %q", tc.want)
			}
			if res.Failure.Phase != PhaseInit || res.Failure.Op != -1 {
				t.Errorf("Failure = %+v, want PhaseInit/-1", res.Failure)
			}
			if !strings.Contains(res.Failure.Message, tc.want) {
				t.Errorf("Failure.Message = %q, want substring %q", res.Failure.Message, tc.want)
			}
			if len(res.Splits) != 0 {
				t.Errorf("Splits = %v, want none for a machine that never ran", res.Splits)
			}
		})
	}
}

func TestFailureError(t *testing.T) {
	var _ error = (*Failure)(nil)
	f := &Failure{Phase: PhaseApply, Op: 2, Message: "boom"}
	if s := f.Error(); s != "apply (op 2): boom" {
		t.Errorf("apply Failure.Error() = %q, want %q", s, "apply (op 2): boom")
	}
	initFail := &Failure{Phase: PhaseInit, Op: -1, Message: "bad init"}
	if s := initFail.Error(); s != "init: bad init" {
		t.Errorf("init Failure.Error() = %q, want %q", s, "init: bad init")
	}
	var nilFailure *Failure
	if s := nilFailure.Error(); s != "<nil>" {
		t.Errorf("(*Failure)(nil).Error() = %q, want \"<nil>\"", s)
	}
}

func TestForwardsReports(t *testing.T) {
	if name := runtime.FuncForPC(reflect.ValueOf(callsite).Pointer()).Name(); !strings.HasPrefix(name, pkgPrefix) {
		t.Fatalf("runtime name of callsite = %q, want prefix pkgPrefix = %q", name, pkgPrefix)
	}
	if !forwardsReports(pkgPrefix + "(*T).Errorf") {
		t.Errorf("forwardsReports(%q) = false, want true", pkgPrefix+"(*T).Errorf")
	}
	if !forwardsReports(pkgPrefix + "(*execution[int]).Fatalf") {
		t.Errorf("forwardsReports(%q) = false, want true", pkgPrefix+"(*execution[int]).Fatalf")
	}
	if forwardsReports("example.com/other.(*T).Errorf") {
		t.Error("forwardsReports matched foreign package")
	}
	if got := panicSite(); got != "" {
		t.Errorf("panicSite() outside panic = %q, want empty", got)
	}
}

// TestExecBubble checks that a Bubble machine runs through Exec inside a
// bubble the caller creates, where its sequence can block on fake time.
func TestExecBubble(t *testing.T) {
	m := Machine[int]{
		Bubble: true,
		Init:   func(*T) int { return 0 },
		Ops: []Op[int]{{Name: "sleep", Apply: func(*T, int) {
			time.Sleep(time.Hour)
		}}},
	}
	var res Result
	synctest.Test(t, func(*testing.T) { res = m.Exec([]byte{0, 0}) })
	if res.Failure != nil {
		t.Fatalf("Exec in a bubble: %v", res.Failure)
	}
	if len(res.Records) != 2 {
		t.Errorf("Exec in a bubble ran %d ops, want 2", len(res.Records))
	}
}

// TestHelperSite checks that a failure reported inside a function marked
// with T.Helper is attributed to the helper's caller, so that the same
// helper failing from two ops gives two distinct failures.
func TestHelperSite(t *testing.T) {
	check := func(t *T, marked bool) {
		if marked {
			t.Helper()
		}
		t.Errorf("mismatch")
	}
	site := func(marked bool, op int) string {
		m := Machine[int]{
			Init: func(*T) int { return 0 },
			Ops: []Op[int]{
				{Name: "a", Apply: func(t *T, _ int) { check(t, marked) }},
				{Name: "b", Apply: func(t *T, _ int) { check(t, marked) }},
			},
		}
		f := m.Exec([]byte{byte(op)}).Failure
		if f == nil {
			t.Fatalf("op %d: no failure", op)
		}
		return f.site
	}
	if a, b := site(false, 0), site(false, 1); a != b {
		t.Errorf("unmarked helper: sites %q and %q differ, want both inside the helper", a, b)
	}
	if a, b := site(true, 0), site(true, 1); a == b {
		t.Errorf("marked helper: both ops report site %q, want each op's call", a)
	}
}

func TestExecTestBubble(t *testing.T) {
	m := Machine[int]{
		Bubble: true,
		Init:   func(*T) int { return 0 },
		Ops: []Op[int]{{Name: "wait", Apply: func(t *T, _ int) {
			synctest.Wait() // panic outside a bubble, before sleeping
			time.Sleep(time.Hour)
		}}},
	}
	r := m.ExecTest(t, []byte{0})
	if r.Failure != nil || len(r.Records) != 1 {
		t.Fatalf("wait: records %v, failure %v", r.Records, r.Failure)
	}

	for _, tt := range []struct {
		fail    bool
		phase   Phase
		message string
	}{
		{false, PhaseCleanup, "blocked"},
		{true, PhaseApply, "first failure"},
	} {
		m.Ops[0] = Op[int]{Name: "leak", Apply: func(t *T, _ int) {
			c := make(chan struct{})
			go func() { <-c }()
			if tt.fail {
				t.Errorf("first failure")
			}
		}}
		r := m.ExecTest(t, []byte{0})
		if f := r.Failure; f == nil || f.Phase != tt.phase || f.Op != 0 || !strings.Contains(f.Message, tt.message) {
			t.Errorf("leak (fail=%t): got %v, want %s (op 0) containing %q", tt.fail, f, tt.phase, tt.message)
		}
	}
}

// TestExecTestNoBubble checks that when ExecTest, or Run's execution of
// a case, cannot create its bubble, here because it is called inside one,
// the input does not run and the failure says why, rather than reporting
// a goroutine left blocked at the end of an input.
func TestExecTestNoBubble(t *testing.T) {
	m := Machine[int]{
		Bubble: true,
		Init:   func(*T) int { return 0 },
		Ops:    []Op[int]{{Name: "a", Apply: func(*T, int) {}}},
	}
	synctest.Test(t, func(t *testing.T) {
		for name, exec := range map[string]func() Result{
			"ExecTest":    func() Result { return m.ExecTest(t, []byte{0}) },
			"execTHealth": func() Result { return m.execTHealth(t, []byte{0}, nil, nil, nil, nil) },
		} {
			r := exec()
			f := r.Failure
			if f == nil {
				t.Errorf("%s inside a bubble: records %v, no failure", name, r.Records)
				continue
			}
			if f.Phase != PhaseInit || f.Op != -1 || len(r.Records) != 0 ||
				!strings.Contains(f.Message, "synctest.Run called from within") || strings.Contains(f.format, "deadlock") {
				t.Errorf("%s inside a bubble: records %v, failure %v (format %q); want a PhaseInit failure saying why, not a deadlock", name, r.Records, f, f.format)
			}
		}
	})
}

// TestExecTestBlockedOp checks that an op that blocks forever in the
// bubble is reported as the bubble's deadlock, not as a bubble that
// could not be created.
func TestExecTestBlockedOp(t *testing.T) {
	m := Machine[int]{
		Bubble: true,
		Init:   func(*T) int { return 0 },
		Ops:    []Op[int]{{Name: "block", Apply: func(*T, int) { <-make(chan struct{}) }}},
	}
	for name, exec := range map[string]func() Result{
		"ExecTest":    func() Result { return m.ExecTest(t, []byte{0}) },
		"execTHealth": func() Result { return m.execTHealth(t, []byte{0}, nil, nil, nil, nil) },
	} {
		f := exec().Failure
		if f == nil || f.Phase != PhaseCleanup || f.format != "fuzztape: bubble deadlock" {
			t.Errorf("%s of a blocked op: failure %v; want a PhaseCleanup bubble deadlock", name, f)
		}
	}
}

func TestOnExecReplay(t *testing.T) {
	data := []byte{0, 7, 0, 8}
	calls := 0
	m := Machine[int]{
		Init: func(*T) int { return 0 },
		Ops:  []Op[int]{{Name: "read", Apply: func(t *T, _ int) { t.Byte() }}},
		OnExec: func(got []byte, r Result) {
			calls++
			if !bytes.Equal(got, data) || r.Failure != nil || len(r.Records) != 2 {
				t.Errorf("OnExec(%v, %+v), want %v and two ops", got, r, data)
			}
		},
	}
	m.Exec(data)
	m.ExecTest(t, data)
	m.Shrink(data, nil)
	if calls != 0 {
		t.Fatalf("OnExec called %d times before Replay", calls)
	}
	m.Replay(t, data)
	if calls != 1 {
		t.Errorf("OnExec called %d times after Replay, want 1", calls)
	}
}

func TestOnExecBubble(t *testing.T) {
	var seen []Phase
	m := Machine[int]{
		Bubble: true,
		Init:   func(*T) int { return 0 },
		Ops: []Op[int]{{Name: "leak", Apply: func(*T, int) {
			c := make(chan struct{})
			go func() { <-c }()
		}}},
		OnExec: func(_ []byte, r Result) {
			if r.Failure == nil {
				t.Fatal("OnExec ran before the bubble exit check")
			}
			seen = append(seen, r.Failure.Phase)
		},
	}
	m.execT(t, []byte{0}, nil, nil, nil)
	if !slices.Equal(seen, []Phase{PhaseCleanup}) {
		t.Errorf("OnExec saw %v, want one cleanup failure", seen)
	}
}

func TestFormatRecordsWithStates(t *testing.T) {
	tests := []struct {
		name    string
		records []Record
		want    []string
	}{
		{"no state", []Record{{Name: "inc"}}, []string{"0: inc"}},
		{"one line", []Record{{Name: "inc", State: "n=1"}}, []string{"0: inc => n=1"}},
		{"trailing newline", []Record{{Name: "inc", State: "n=1\r\n"}}, []string{"0: inc => n=1"}},
		{"several lines", []Record{{Name: "put", Args: "k", State: "a=1\nb=2\n"}},
			[]string{"0: put(k)\n\t    => a=1\n\t       b=2"}},
		{"indices", []Record{
			{Name: "inc", State: "n=1"},
			{Name: "dec", Outcome: Rejected, Reason: "empty", State: "n=1"},
			{Name: "boom", Outcome: Failed, Reason: "panicked: x"},
		}, []string{"0: inc => n=1", "1: dec (rejected: empty) => n=1", "2: boom (panicked: x)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatRecordsWithStates(tt.records); !slices.Equal(got, tt.want) {
				t.Errorf("formatRecordsWithStates = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRejectfOutsideOp(t *testing.T) {
	tests := []struct {
		name  string
		init  func(*T) *int
		check func(*T, *int)
		phase Phase
		where string
	}{
		{
			name:  "init",
			init:  func(t *T) *int { t.Rejectf("no"); return nil },
			phase: PhaseInit,
			where: "in Init",
		},
		{
			name: "check",
			init: func(*T) *int { return new(int) },
			check: func(t *T, n *int) {
				if *n > 0 {
					t.Rejectf("no")
				}
			},
			phase: PhaseCheck,
			where: "in Check after inc",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := Machine[*int]{
				Init:  tt.init,
				Check: tt.check,
				Ops:   []Op[*int]{{Name: "inc", Apply: func(_ *T, n *int) { *n++ }}},
			}
			r := m.Exec(make([]byte, 16))
			want := "fuzztape: Rejectf called outside an op, " + tt.where
			if r.Failure == nil || r.Failure.Phase != tt.phase || r.Failure.Message != want {
				t.Fatalf("Failure = %+v, want %s failure %q", r.Failure, tt.phase, want)
			}
		})
	}
}

func TestShrinkSplits(t *testing.T) {
	for _, mode := range []string{"choices", "bytes"} {
		t.Run(mode, func(t *testing.T) {
			setShrink(t, mode)
			m := Machine[int]{
				MaxOps: 1,
				Init:   func(*T) int { return 0 },
				Ops:    []Op[int]{{Name: "step", Apply: func(*T, int) {}}},
			}
			check := func(t *testing.T) {
				data := []byte{1, 2, 3}
				want := m.Exec(data).Splits
				got := m.Shrink(data, func(r Result) bool { return slices.Equal(r.Splits, want) })
				if !bytes.Equal(got, []byte{0}) {
					t.Fatalf("Shrink = %x, want 00 with splits %v", got, want)
				}
			}
			check(t)
			m.Bubble = true
			synctest.Test(t, check)
		})
	}
}

func TestShrinkSplitBoundaries(t *testing.T) {
	for _, mode := range []string{"choices", "bytes"} {
		t.Run(mode, func(t *testing.T) {
			setShrink(t, mode)
			for _, kind := range []string{"nested", "fatal", "error", "init", "overrun", "invalid"} {
				t.Run(kind, func(t *testing.T) {
					checkShrinkSplits(t, kind)
				})
			}
		})
	}
}

// Compare every predicate call with a fresh Exec on the same input.
// Scribbling on the public offsets must not change the reducer's cuts.
func checkShrinkSplits(t *testing.T, kind string) {
	var input []byte
	m := Machine[int]{
		Init: func(ft *T) int {
			input = slices.Clone(ft.Tape.Remaining())
			ft.Span("init", func() { ft.Byte() })
			if kind == "init" || kind == "overrun" {
				if kind == "overrun" {
					for range 10 {
						ft.Byte()
					}
				}
				ft.Fatalf("init")
			}
			return 0
		},
		Ops: []Op[int]{{Name: "step", Apply: func(ft *T, _ int) {
			ft.Span("outer", func() {
				ft.Span("arg", func() {
					if ft.Byte() == 8 {
						switch kind {
						case "fatal":
							ft.Fatalf("eight")
						case "error":
							ft.Errorf("eight")
						}
					}
				})
			})
		}}},
	}
	data := []byte{9, 0, 7, 0, 8, 0, 6, 0}
	if kind == "invalid" {
		m.Ops = nil
	}
	var retained [][]int
	out := m.Shrink(data, func(r Result) bool {
		want := m.Exec(input).Splits
		if !slices.Equal(r.Splits, want) {
			t.Fatalf("input %x: splits %v, Exec gave %v", input, r.Splits, want)
		}
		for i := range r.Splits {
			r.Splits[i] = 1 << 20
		}
		retained = append(retained, append(r.Splits, 1<<20))
		return r.Failure != nil || len(r.Records) >= 2
	})
	if len(retained) < 2 {
		t.Fatal("predicate never saw a shrink attempt")
	}
	for _, s := range retained {
		for _, v := range s {
			if v != 1<<20 {
				t.Fatalf("retained splits changed: %v", s)
			}
		}
	}
	if kind == "fatal" && len(out) >= len(data) {
		t.Errorf("failed to shrink %x", data)
	}
}
