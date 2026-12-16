package fuzztape

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// reportChildEnv selects the machine TestReportChild runs.
const reportChildEnv = "FUZZTAPE_REPORT_CHILD"

type reportAccount struct{ balance int }

func (a *reportAccount) String() string { return "balance=" + strconv.Itoa(a.balance) }

// reportMachine is a bank account whose withdrawals may overdraw it,
// unless fixed is set.
func reportMachine(fixed bool) Machine[*reportAccount] {
	return Machine[*reportAccount]{
		Name:   "TestReportChild",
		MaxOps: 8,
		Init:   func(*T) *reportAccount { return new(reportAccount) },
		Ops: []Op[*reportAccount]{
			NewRecordedOp("deposit", IntRange(1, 20), strconv.Itoa, func(_ *T, a *reportAccount, v int) {
				a.balance += v
			}),
			NewRecordedOp("withdraw", IntRange(1, 20), strconv.Itoa, func(_ *T, a *reportAccount, v int) {
				if fixed && v > a.balance {
					return
				}
				a.balance -= v
			}),
		},
		Check: func(t *T, a *reportAccount) {
			if a.balance < 0 {
				t.Fatalf("balance negative: %d", a.balance) // reportCheckLine
			}
		},
	}
}

func TestRecordState(t *testing.T) {
	m := Machine[*reportAccount]{
		Init: func(*T) *reportAccount { return new(reportAccount) },
		Ops: []Op[*reportAccount]{{Name: "add", Apply: func(t *T, a *reportAccount) {
			a.balance++
			if a.balance == 2 {
				t.Fatalf("stop")
			}
		}}},
	}
	data := []byte{0, 0}
	r := m.exec1(data, nil, &choiceLog{states: true})
	if len(r.Records) != 2 || r.Records[0].State != "balance=1" || r.Records[1].State != "balance=2" {
		t.Errorf("states after add and Fatalf = %+v, want balance=1 and balance=2", r.Records)
	}
	for _, r := range []Result{m.Exec(data), m.ExecTest(t, data)} {
		if len(r.Records) != 2 || r.Records[0].State != "" || r.Records[1].State != "" {
			t.Errorf("single input = %+v, want two ops without states", r.Records)
		}
	}
}

type omitCounter struct{ n int }

func (c *omitCounter) String() string { return "n=" + strconv.Itoa(c.n) }

// TestOmitState replays a failing input in a child process and checks
// that the op log shows the state after each op unless Init calls
// T.OmitState. A call from an op, or with no log, changes nothing.
func TestOmitState(t *testing.T) {
	if mode := os.Getenv("FUZZTAPE_OMITSTATE"); mode != "" {
		t.Chdir(t.TempDir())
		m := Machine[*omitCounter]{
			Init: func(t *T) *omitCounter {
				if mode == "init" {
					t.OmitState()
				}
				return new(omitCounter)
			},
			Ops: []Op[*omitCounter]{{Name: "dec", Apply: func(t *T, c *omitCounter) {
				if mode == "op" {
					t.OmitState()
				}
				c.n--
			}}},
			Check: func(t *T, c *omitCounter) {
				if c.n < -1 {
					t.Fatalf("n = %d", c.n)
				}
			},
		}
		m.Run(t, 1)
		return
	}

	m := Machine[*omitCounter]{
		Init: func(t *T) *omitCounter { t.OmitState(); return new(omitCounter) },
		Ops:  []Op[*omitCounter]{{Name: "dec", Apply: func(_ *T, c *omitCounter) { c.n-- }}},
	}
	if r := m.Exec([]byte{0}); len(r.Records) != 1 || r.Failure != nil {
		t.Errorf("Exec = %+v, want one passing op", r)
	}
	NewT(t, nil).OmitState()

	for _, tt := range []struct {
		mode string
		want string
	}{
		{"keep", `0: dec => n=-1\n\s+1: dec => n=-2\n`},
		{"init", `0: dec\n\s+1: dec\n`},
		{"op", `0: dec => n=-1\n\s+1: dec => n=-2\n`},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOmitState$", formatReplayFlag(0, []byte{0, 0}))
			cmd.Env = append(os.Environ(), "FUZZTAPE_OMITSTATE="+tt.mode)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("replay passed; output:\n%s", out)
			}
			if !regexp.MustCompile(`op sequence \(2 ops\):\n\s+` + tt.want).Match(out) {
				t.Errorf("op log does not match %#q; output:\n%s", tt.want, out)
			}
			if tt.mode == "init" && strings.Contains(string(out), "n=") {
				t.Errorf("output formats the state; output:\n%s", out)
			}
		})
	}
}

// TestOmitStateReport runs two failing machines in turn in a child
// process, the first calling T.OmitState from Init and the second not.
// The first's failure report has no states: not in the op log, the
// Records passed to OnFailure, or the ops of its -fuzztape.report
// record. The second's has them all, so OmitState does not carry over
// to the next input.
func TestOmitStateReport(t *testing.T) {
	if os.Getenv("FUZZTAPE_OMITSTATE_REPORT") != "" {
		t.Chdir(t.TempDir())
		for _, name := range []string{"omit", "keep"} {
			t.Run(name, func(t *testing.T) {
				Machine[*omitCounter]{
					Init: func(t *T) *omitCounter {
						if name == "omit" {
							t.OmitState()
						}
						return new(omitCounter)
					},
					Ops: []Op[*omitCounter]{{Name: "dec", Apply: func(_ *T, c *omitCounter) { c.n-- }}},
					Check: func(t *T, c *omitCounter) {
						if c.n < -1 {
							t.Fatalf("n = %d", c.n)
						}
					},
					OnFailure: func(t *testing.T, _ []byte, r Result) {
						for i, rec := range r.Records {
							t.Logf("ONFAILURE %s %d %s state=%q", name, i, rec.Name, rec.State)
						}
					},
				}.Run(t, 1)
			})
		}
		return
	}

	report := filepath.Join(t.TempDir(), "report.ndjson")
	cmd := exec.Command(os.Args[0], "-test.run=^TestOmitStateReport$", "-test.v", "-fuzztape.seed=1", "-fuzztape.report="+report)
	cmd.Env = append(os.Environ(), "FUZZTAPE_OMITSTATE_REPORT=1")
	b, err := cmd.CombinedOutput()
	out := string(b)
	if err == nil {
		t.Fatalf("failing machines passed; output:\n%s", out)
	}
	ops := map[string][]any{}
	for _, rec := range readReport(t, report) {
		if rec["kind"] == "failure" {
			name, _ := rec["test"].(string)
			ops[name[strings.LastIndex(name, "/")+1:]], _ = rec["ops"].([]any)
		}
	}

	tests := []struct {
		name   string
		log    string // the logged op sequence
		states []string
	}{
		{"omit", `op sequence \(2 ops\):\n\s+0: dec\n\s+1: dec\n`, []string{"", ""}},
		{"keep", `op sequence \(2 ops\):\n\s+0: dec => n=-1\n\s+1: dec => n=-2\n`, []string{"n=-1", "n=-2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !regexp.MustCompile(tt.log).MatchString(out) {
				t.Errorf("op log does not match %#q; output:\n%s", tt.log, out)
			}
			for i, want := range tt.states {
				line := fmt.Sprintf("ONFAILURE %s %d dec state=%q", tt.name, i, want)
				if !strings.Contains(out, line) {
					t.Errorf("output lacks %q; output:\n%s", line, out)
				}
			}
			if len(ops[tt.name]) != len(tt.states) {
				t.Fatalf("report record has ops %v, want %d", ops[tt.name], len(tt.states))
			}
			for i, want := range tt.states {
				op, _ := ops[tt.name][i].(map[string]any)
				if got, _ := op["state"].(string); got != want {
					t.Errorf("report op %d state = %q, want %q", i, got, want)
				}
				if _, ok := op["state"]; want == "" && ok {
					t.Errorf("report op %d has a state key: %v", i, op)
				}
			}
		})
	}
}

// TestReportChild is run as a child process by the report tests. It
// runs in the directory $FUZZTAPE_REPORT_DIR, so that a corpus file
// one run saves is a seed the next run replays.
func TestReportChild(t *testing.T) {
	mode := os.Getenv(reportChildEnv)
	if mode == "" {
		t.Skip("run by the report tests")
	}
	if dir := os.Getenv("FUZZTAPE_REPORT_DIR"); dir != "" {
		t.Chdir(dir)
	}
	switch mode {
	case "fail", "fixed", "few":
		m := reportMachine(mode != "fail")
		var inits, execs, failing int
		init := m.Init
		m.Init = func(t *T) *reportAccount { inits++; return init(t) }
		m.OnExec = func(data []byte, r Result) {
			execs++
			if r.Failure != nil {
				failing++
			}
		}
		m.OnFailure = func(t *testing.T, data []byte, r Result) {
			for i, rec := range r.Records {
				t.Logf("ONFAILURE %d %s(%s) state=%s", i, rec.Name, rec.Args, rec.State)
			}
		}
		defer func() { t.Logf("INITS=%d EXECS=%d FAILING=%d", inits, execs, failing) }()
		n := 200
		if mode == "few" {
			n = 10
		}
		m.Run(t, n)
	case "dead":
		m := Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "inc", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "never", When: func(*int) bool { return false }, Apply: func(*T, *int) {}},
			},
		}
		m.Run(t, 100)
	case "prop":
		Machine[int]{
			MaxOps: 1,
			Init:   func(*T) int { return 0 },
			Ops: []Op[int]{{Name: "prop", Apply: func(t *T, _ int) {
				if n := t.IntN(100); n > 50 {
					t.Fatalf("n = %d > 50", n)
				}
			}}},
		}.Run(t, 200)
	case "checkpanic":
		Machine[int]{
			Name:  "TestReportChild",
			Init:  func(*T) int { return 0 },
			Ops:   []Op[int]{{Name: "inc", Apply: func(*T, int) {}}},
			Check: func(*T, int) { panic("boom") },
		}.Run(t, 100)
	case "initfail":
		Machine[int]{
			Name: "TestReportChild",
			Init: func(t *T) int { t.Fatalf("no system"); return 0 },
			Ops:  []Op[int]{{Name: "inc", Apply: func(*T, int) {}}},
		}.Run(t, 100)
	case "initpanic":
		Machine[int]{
			Name: "TestReportChild",
			Init: func(*T) int { panic("boom") },
			Ops:  []Op[int]{{Name: "inc", Apply: func(*T, int) {}}},
		}.Run(t, 100)
	case "reject":
		m := Machine[*int]{
			Init: func(*T) *int { return new(int) },
			Ops:  []Op[*int]{{Name: "no", Apply: func(t *T, _ *int) { t.Rejectf("never") }}},
		}
		m.Run(t, 1000)
	case "append":
		n, _ := strconv.Atoi(os.Getenv("FUZZTAPE_REPORT_N"))
		for i := range n {
			if err := appendReport(string(*reportFile), map[string]any{"pid": os.Getpid(), "i": i, "pad": strings.Repeat("x", 3000)}); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatalf("unknown mode %q", mode)
	}
}

// runReportChild runs TestReportChild in mode, in dir, with args, and
// returns its output and whether it passed.
func runReportChild(t *testing.T, mode, dir string, args ...string) (string, bool) {
	t.Helper()
	run := "-test.run=^TestReportChild$"
	if len(args) > 0 && strings.HasPrefix(args[0], "-test.run=") {
		run, args = args[0], args[1:]
	}
	cmd := exec.Command(os.Args[0], append([]string{run, "-test.v"}, args...)...)
	cmd.Env = append(os.Environ(), reportChildEnv+"="+mode, "FUZZTAPE_REPORT_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if _, ok := err.(*exec.ExitError); err != nil && !ok {
		t.Fatal(err)
	}
	return string(out), err == nil
}

// readReport reads the records of a report file, as generic maps and
// as failure records.
func readReport(t *testing.T, name string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var recs []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("report line %d (%d bytes) is not JSON: %v", len(recs)+1, len(sc.Bytes()), err)
		}
		recs = append(recs, m)
	}
	return recs
}

func asFailure(t *testing.T, m map[string]any) failureRecord {
	t.Helper()
	b, _ := json.Marshal(m)
	var f failureRecord
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// checkLine is the line of reportMachine's Check that fails.
func checkLine(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("report_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "// reportCheck"+"Line") {
			return "report_test.go:" + strconv.Itoa(i+1)
		}
	}
	t.Fatal("no check line")
	return ""
}

// TestReportRoundTrip runs a failing machine with -fuzztape.report, reads
// the failure record back, and replays its token: in process, where it
// must fail as recorded, and through -fuzztape.replay, which must write a
// replay record of the same failure. The saved input then fails as a
// seed, which must write a record with a token and states too, and the
// token passes once the bug is fixed.
func TestReportRoundTrip(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(t.TempDir(), "report.ndjson")
	site := checkLine(t)

	out, ok := runReportChild(t, "fail", dir, "-fuzztape.seed=1", "-fuzztape.report="+report)
	if ok {
		t.Fatalf("failing machine passed:\n%s", out)
	}
	recs := readReport(t, report)
	if len(recs) != 1 {
		t.Fatalf("got %d records, want 1:\n%v", len(recs), recs)
	}
	if recs[0]["v"] != float64(1) || recs[0]["kind"] != "failure" {
		t.Fatalf("record v, kind = %v, %v, want 1, failure", recs[0]["v"], recs[0]["kind"])
	}
	if execs, failing := checkOnExec(t, out); failing < 2 || execs <= failing {
		t.Errorf("OnExec saw %d executions, %d failing, want passing cases and shrink attempts", execs, failing)
	}
	search := asFailure(t, recs[0])
	if search.Source != "search" || search.Test != "TestReportChild" || search.Package != "github.com/tmc/fuzztape" {
		t.Errorf("source, test, package = %q, %q, %q", search.Source, search.Test, search.Package)
	}
	if search.Phase != PhaseCheck || search.Site != site || !strings.HasPrefix(search.Message, "balance negative: ") {
		t.Errorf("phase, site, message = %q, %q, %q; want check, %q, balance negative", search.Phase, search.Site, search.Message, site)
	}
	if search.Format != "balance negative: %d" {
		t.Errorf("format = %q, want the unexpanded format string", search.Format)
	}
	if len(search.Ops) == 0 || search.Op != len(search.Ops)-1 {
		t.Fatalf("op %d of %d ops", search.Op, len(search.Ops))
	}
	last := search.Ops[len(search.Ops)-1]
	if last.Name != "withdraw" || last.Outcome != "applied" || last.State != "balance="+strings.TrimPrefix(search.Message, "balance negative: ") {
		t.Errorf("last op = %+v, want withdraw applied with the negative balance as its state", last)
	}
	for i, op := range search.Ops {
		if op.State == "" || op.Args == "" {
			t.Errorf("op %d = %+v, want args and state", i, op)
		}
	}
	if !strings.Contains(search.Replay, "-fuzztape.replay="+search.Token) {
		t.Errorf("replay %q does not carry token %q", search.Replay, search.Token)
	}
	if !strings.HasPrefix(search.Corpus, "testdata/fuzz/TestReportChild/") {
		t.Errorf("corpus = %q", search.Corpus)
	}
	if !strings.Contains(out, "replay: "+search.Replay) {
		t.Errorf("log does not print the recorded replay command %q", search.Replay)
	}
	if !strings.Contains(out, fmt.Sprintf("ONFAILURE %d withdraw(%s) state=%s", len(search.Ops)-1, last.Args, last.State)) {
		t.Errorf("OnFailure Result lacks arguments or state:\n%s", out)
	}

	// The token decodes to an input that fails as recorded.
	test, data, err := DecodeReplayToken(search.Token)
	if err != nil {
		t.Fatal(err)
	}
	if test != "TestReportChild" {
		t.Errorf("token test = %q", test)
	}
	r := reportMachine(false).Exec(data)
	if r.Failure == nil || r.Failure.Phase != search.Phase || r.Failure.Op != search.Op || r.Failure.Message != search.Message || relSite(r.Failure.site) != search.Site {
		t.Errorf("Exec(token data) failure = %+v, want %s op %d %q at %s", r.Failure, search.Phase, search.Op, search.Message, search.Site)
	}

	// Replaying the token writes a replay record of the same failure.
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	out, ok = runReportChild(t, "fail", dir, "-fuzztape.replay="+search.Token, "-fuzztape.report="+report)
	if ok {
		t.Fatalf("replay passed:\n%s", out)
	}
	recs = readReport(t, report)
	if len(recs) != 1 {
		t.Fatalf("replay: got %d records, want 1", len(recs))
	}
	replay := asFailure(t, recs[0])
	if replay.Source != "replay" || replay.Token != search.Token {
		t.Errorf("replay source, token = %q, %q", replay.Source, replay.Token)
	}
	sameRecord(t, "replay", replay, search)
	if execs, failing := checkOnExec(t, out); execs != 1 || failing != 1 {
		t.Errorf("OnExec saw %d executions, %d failing, want one failing execution", execs, failing)
	}
	if !strings.Contains(out, "=> balance=") {
		t.Errorf("replay log prints no post-op states:\n%s", out)
	}
	// The token Run printed carries the ops it selected, so the replay
	// checks that it selected the same ones.
	if want := fmt.Sprintf("replay verified: selected the token's %d ops", len(search.Ops)); !strings.Contains(out, want) {
		t.Errorf("replay log lacks %q:\n%s", want, out)
	}

	// The saved input now fails as a seed.
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	out, ok = runReportChild(t, "fail", dir, "-fuzztape.report="+report)
	if ok {
		t.Fatalf("seed passed:\n%s", out)
	}
	recs = readReport(t, report)
	if len(recs) != 1 {
		t.Fatalf("seed: got %d records, want 1", len(recs))
	}
	seed := asFailure(t, recs[0])
	if seed.Source != "seed" || seed.Corpus != search.Corpus || seed.Token == "" {
		t.Errorf("seed source, corpus, token = %q, %q, %q", seed.Source, seed.Corpus, seed.Token)
	}
	sameRecord(t, "seed", seed, search)
	if execs, failing := checkOnExec(t, out); execs != 1 || failing != 1 {
		t.Errorf("OnExec saw %d executions, %d failing, want one failing execution", execs, failing)
	}
	wantAll(t, out, "replay: "+seed.Replay, "=> balance=")

	// Fixed, the token passes, and says so.
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	out, ok = runReportChild(t, "fixed", dir, "-fuzztape.replay="+search.Token, "-fuzztape.report="+report)
	if !ok {
		t.Fatalf("replay of fixed machine failed:\n%s", out)
	}
	if execs, failing := checkOnExec(t, out); execs != 1 || failing != 0 {
		t.Errorf("OnExec saw %d executions, %d failing, want one passing execution", execs, failing)
	}
	recs = readReport(t, report)
	if len(recs) != 1 || recs[0]["kind"] != "pass" || recs[0]["source"] != "replay" || recs[0]["token"] != search.Token {
		t.Errorf("fixed replay records = %v, want one pass record for the token", recs)
	}
}

func sameRecord(t *testing.T, what string, got, want failureRecord) {
	t.Helper()
	if got.Phase != want.Phase || got.Op != want.Op || got.Message != want.Message || got.Site != want.Site || len(got.Ops) != len(want.Ops) {
		t.Errorf("%s failure = %s op %d %q at %s (%d ops), want %s op %d %q at %s (%d ops)", what,
			got.Phase, got.Op, got.Message, got.Site, len(got.Ops), want.Phase, want.Op, want.Message, want.Site, len(want.Ops))
		return
	}
	for i := range got.Ops {
		if got.Ops[i] != want.Ops[i] {
			t.Errorf("%s op %d = %+v, want %+v", what, i, got.Ops[i], want.Ops[i])
		}
	}
}

// checkOnExec checks for one call of OnExec per call of Init.
func checkOnExec(t *testing.T, out string) (execs, failing int) {
	t.Helper()
	_, counts, ok := strings.Cut(out, "INITS=")
	if !ok {
		t.Fatalf("missing execution counts:\n%s", out)
	}
	var inits int
	if _, err := fmt.Sscanf(counts, "%d EXECS=%d FAILING=%d", &inits, &execs, &failing); err != nil {
		t.Fatal(err)
	}
	if execs != inits {
		t.Errorf("OnExec ran %d times, Init ran %d times", execs, inits)
	}
	return execs, failing
}

// TestReportHealth checks the health records of a passing and a
// failing census.
func TestReportHealth(t *testing.T) {
	for _, tt := range []struct {
		mode   string
		failed bool
		ops    []string
		notes  []any
	}{
		{"fixed", false, []string{"deposit", "withdraw"}, nil},
		{"few", false, []string{"deposit", "withdraw"}, []any{"checks skipped: 10 cases, fewer than MinCases 20"}},
		{"dead", true, []string{"inc", "never"}, nil},
		{"reject", true, []string{"no"}, nil}, // stops early
	} {
		t.Run(tt.mode, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "report.ndjson")
			out, ok := runReportChild(t, tt.mode, t.TempDir(), "-fuzztape.seed=1", "-fuzztape.report="+report)
			if ok == tt.failed {
				t.Fatalf("passed = %v, want %v:\n%s", ok, !tt.failed, out)
			}
			recs := readReport(t, report)
			if len(recs) != 1 || recs[0]["kind"] != "health" || recs[0]["failed"] != tt.failed {
				t.Fatalf("records = %v, want one health record with failed %v", recs, tt.failed)
			}
			fs, _ := recs[0]["failures"].([]any)
			if tt.failed != (len(fs) > 0) || recs[0]["summary"] == "" {
				t.Errorf("summary %q, failures %v", recs[0]["summary"], fs)
			}
			if notes, _ := recs[0]["notes"].([]any); !slices.Equal(notes, tt.notes) {
				t.Errorf("notes = %q, want %q", notes, tt.notes)
			}
			checkHealthCounts(t, recs[0], tt.ops)
		})
	}
}

// Check the wire names even for zero counts, and compare the totals
// with both the summary and the counts for individual ops.
func checkHealthCounts(t *testing.T, rec map[string]any, names []string) {
	t.Helper()
	count := func(m map[string]any, key string) int {
		t.Helper()
		n, ok := m[key].(float64)
		if !ok || n < 0 || n != float64(int(n)) {
			t.Fatalf("invalid %q in %v", key, m)
		}
		return int(n)
	}
	c, _ := rec["counts"].(map[string]any)
	cases := count(c, "cases")
	valid, rejected := count(c, "valid"), count(c, "rejected")
	stuck, overrun := count(c, "no_op_enabled"), count(c, "overrun")
	sel, rej := count(c, "ops_selected"), count(c, "ops_rejected")
	want := fmt.Sprintf("%d cases: %d valid, %d rejected (%d with no op enabled), %d overrun; ops: %d selected, %d rejected",
		cases, valid, rejected, stuck, overrun, sel, rej)
	if rec["v"] != float64(1) || rec["summary"] != want || cases == 0 || valid+rejected+overrun != cases {
		t.Errorf("inconsistent health record: %v", rec)
	}
	ops, _ := rec["ops"].([]any)
	if len(ops) != len(names) {
		t.Fatalf("ops = %v, want %v", ops, names)
	}
	var selected, rejectedOps int
	for i, v := range ops {
		op, _ := v.(map[string]any)
		n, r := count(op, "selected"), count(op, "rejected")
		if op["name"] != names[i] || count(op, "enabled") < n || count(op, "applied")+r != n {
			t.Errorf("inconsistent counts for %s: %v", names[i], op)
		}
		selected += n
		rejectedOps += r
	}
	if selected != sel || rejectedOps != rej {
		t.Errorf("ops sum to %d selected and %d rejected, want %d and %d", selected, rejectedOps, sel, rej)
	}
}

// TestReportAppendParallel appends from several processes and
// goroutines at once, as go test does with several packages and
// parallel tests, and checks that every line arrives whole.
func TestReportAppendParallel(t *testing.T) {
	const procs, perProc, goroutines = 4, 50, 4
	report := filepath.Join(t.TempDir(), "report.ndjson")
	var wg sync.WaitGroup
	for range procs {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestReportChild$", "-fuzztape.report="+report)
			cmd.Env = append(os.Environ(), reportChildEnv+"=append", "FUZZTAPE_REPORT_N="+strconv.Itoa(perProc))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child: %v\n%s", err, out)
			}
		})
	}
	for g := range goroutines {
		wg.Go(func() {
			for i := range perProc {
				if err := appendReport(report, map[string]any{"g": g, "i": i, "pad": strings.Repeat("y", 3000)}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := len(readReport(t, report)); n != (procs+goroutines)*perProc {
		t.Errorf("got %d whole lines, want %d", n, (procs+goroutines)*perProc)
	}
}

func TestRelSiteDownloadedToolchain(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "pkg", "mod")
	root := filepath.Join(cache, "golang.org", "toolchain@v0.0.1-go1.27.0.linux-amd64")
	for _, tt := range []struct{ file, want string }{
		{filepath.Join(root, "src", "runtime", "panic.go"), "$GOROOT/src/runtime/panic.go:9"},
		{filepath.Join(cache, "example.com", "m@v1.2.0", "x.go"), "example.com/m@v1.2.0/x.go:9"},
	} {
		if got := relSiteIn(tt.file+":9", root); got != tt.want {
			t.Errorf("site for %q = %q, want %q", tt.file, got, tt.want)
		}
	}
}

func TestRelSite(t *testing.T) {
	root := moduleRoot()
	if root == "" {
		t.Skip("no module root")
	}
	goroot := runtime.GOROOT()
	tests := []struct {
		name, site, want string
	}{
		{"module", filepath.Join(root, "report_test.go") + ":12", "report_test.go:12"},
		{"subdir", filepath.Join(root, "budget", "budget.go") + ":3", "budget/budget.go:3"},
		{"modcache", "/home/u/go/pkg/mod/example.com/m@v1.2.0/x.go:5", "example.com/m@v1.2.0/x.go:5"},
		{"goroot", filepath.Join(goroot, "src", "runtime", "panic.go") + ":9", "$GOROOT/src/runtime/panic.go:9"},
		{"elsewhere", filepath.Join(filepath.Dir(root), "zz-not-a-module", "y.go") + ":7", "y.go:7"},
		{"trimpath", "github.com/tmc/fuzztape/x.go:4", "github.com/tmc/fuzztape/x.go:4"},
		{"synctest", "synctest.Test", "synctest.Test"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := relSite(tt.site); got != tt.want {
				t.Errorf("relSite(%q) = %q, want %q", tt.site, got, tt.want)
			}
		})
	}
}

// TestReportReplayFiltered checks that a replay -test.run filters out
// writes no verdict: a pass record there would be a lie.
func TestReportReplayFiltered(t *testing.T) {
	dir := t.TempDir()
	tok := encodeReplayTokenFor("TestReportChild", 0, []byte{1, 1, 1}, nil)
	if r := reportMachine(false).Exec([]byte{1, 1, 1}); r.Failure == nil {
		t.Fatal("token input passes; want one that fails")
	}
	report := filepath.Join(dir, "report.ndjson")
	out, ok := runReportChild(t, "fail", dir, "-test.run=^TestReportChild$/^nomatch$", "-fuzztape.replay="+tok, "-fuzztape.report="+report)
	if !ok {
		t.Fatalf("filtered replay failed:\n%s", out)
	}
	if _, err := os.Stat(report); !os.IsNotExist(err) {
		t.Errorf("filtered replay wrote records: %v", readReport(t, report))
	}
}

// TestReportRejected checks that a replay token that gives no verdict
// on its input writes a "rejected" record, and fails the test.
func TestReportRejected(t *testing.T) {
	data := []byte{1, 1, 1}
	m := reportMachine(false)
	other := &replayTrace{table: opTableHash(m.Ops), tableLen: len(m.Ops), ops: []string{"nosuchop"}}
	tests := []struct {
		name   string
		tok    string
		reason string
	}{
		{"damaged", "ft1_AAAA", "replay token"},
		{"other test", encodeReplayTokenFor("TestOther", 0, data, nil), "is for test TestOther"},
		{"other ops", encodeReplayTokenFor("TestReportChild", 0, data, other), "replay token incompatible"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "report.ndjson")
			out, ok := runReportChild(t, "fail", t.TempDir(), "-fuzztape.replay="+tt.tok, "-fuzztape.report="+report)
			if ok {
				t.Fatalf("replay of rejected token passed:\n%s", out)
			}
			recs := readReport(t, report)
			if len(recs) != 1 || recs[0]["kind"] != "rejected" || recs[0]["source"] != "replay" || recs[0]["token"] != tt.tok || recs[0]["test"] != "TestReportChild" {
				t.Fatalf("records = %v, want one rejected record for the token", recs)
			}
			if reason, _ := recs[0]["reason"].(string); !strings.Contains(reason, tt.reason) {
				t.Errorf("reason = %q, want it to contain %q", reason, tt.reason)
			}
		})
	}
}

// TestReportEnv checks that FUZZTAPE_REPORT sets the report file in a
// test binary, which go test ./... needs when some packages do not
// import fuzztape and so reject -fuzztape.report.
func TestReportEnv(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.ndjson")
	t.Setenv("FUZZTAPE_REPORT", report)
	out, ok := runReportChild(t, "fail", t.TempDir(), "-fuzztape.seed=1")
	if ok {
		t.Fatalf("failing machine passed:\n%s", out)
	}
	if recs := readReport(t, report); len(recs) != 1 || recs[0]["kind"] != "failure" {
		t.Errorf("records = %v, want one failure record", recs)
	}
}

func TestReportFailuresAll(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.ndjson")
	out, ok := runReportChild(t, "fail", t.TempDir(), "-fuzztape.seed=1", "-fuzztape.failures=all", "-fuzztape.report="+report)
	if ok {
		t.Fatalf("failing machine passed:\n%s", out)
	}
	checkOnExec(t, out)
	recs := readReport(t, report)
	if len(recs) != 1 || recs[0]["kind"] != "failure" {
		t.Errorf("records = %v, want one failure", recs)
	}
}

// TestReportSingleOp checks that a single-op machine, writes a
// failure record whose token replays to the same failure.
func TestReportSingleOp(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(t.TempDir(), "report.ndjson")
	out, ok := runReportChild(t, "prop", dir, "-fuzztape.seed=1", "-fuzztape.report="+report)
	if ok {
		t.Fatalf("failing single-op machine passed:\n%s", out)
	}
	recs := readReport(t, report)
	if len(recs) != 1 {
		t.Fatalf("got %d records, want 1", len(recs))
	}
	search := asFailure(t, recs[0])
	if search.Source != "search" || search.Message != "n = 51 > 50" || len(search.Ops) != 1 || search.Ops[0].Name != "prop" {
		t.Errorf("single-op machine failure = %+v, want the shrunk n = 51", search)
	}
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	if out, ok := runReportChild(t, "prop", t.TempDir(), "-fuzztape.replay="+search.Token, "-fuzztape.report="+report); ok {
		t.Fatalf("single-op machine replay passed:\n%s", out)
	}
	recs = readReport(t, report)
	if len(recs) != 1 {
		t.Fatalf("replay: got %d records, want 1", len(recs))
	}
	sameRecord(t, "single-op machine replay", asFailure(t, recs[0]), search)
}

// TestReportRelativeFile checks that a relative report file is
// resolved in the directory the test binary started in, not the one a
// test has changed to.
func TestReportRelativeFile(t *testing.T) {
	start, moved := t.TempDir(), t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestReportChild$", "-fuzztape.seed=1", "-fuzztape.report=rel.ndjson")
	cmd.Dir = start
	cmd.Env = append(os.Environ(), reportChildEnv+"=fail", "FUZZTAPE_REPORT_DIR="+moved)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("failing machine passed:\n%s", out)
	}
	if n := len(readReport(t, filepath.Join(start, "rel.ndjson"))); n != 1 {
		t.Errorf("got %d records in the start directory, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(moved, "rel.ndjson")); err == nil {
		t.Error("report written in the directory the test changed to")
	}
}

// TestReplaySeedsCorpusErrors checks that Run fails, rather than passing
// without replaying them, when its saved seeds cannot be read.
func TestReplaySeedsCorpusErrors(t *testing.T) {
	corpus := filepath.Join("testdata", "fuzz", "TestReportChild")
	tests := []struct {
		name string
		path string // under the corpus's parent; a trailing slash makes a directory
		pass bool
		want string
	}{
		{"file for directory", "TestReportChild", false, corpus},
		{"malformed seed", "TestReportChild/bad", false, filepath.Join(corpus, "bad")},
		{"subdirectory", "TestReportChild/sub/", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, filepath.Dir(corpus), filepath.FromSlash(tt.path))
			var err error
			if strings.HasSuffix(tt.path, "/") {
				err = os.MkdirAll(path, 0o777)
			} else if err = os.MkdirAll(filepath.Dir(path), 0o777); err == nil {
				err = os.WriteFile(path, []byte("not a corpus file\n"), 0o666)
			}
			if err != nil {
				t.Fatal(err)
			}
			out, ok := runReportChild(t, "fixed", dir, "-fuzztape.seed=1")
			if ok != tt.pass {
				t.Fatalf("passed = %v, want %v:\n%s", ok, tt.pass, out)
			}
			if tt.want != "" && !strings.Contains(out, tt.want) {
				t.Errorf("output does not mention %q:\n%s", tt.want, out)
			}
		})
	}
}

// TestReportOutsideOp checks how a machine that fails outside an op is
// reported: the failure record names a panic's type, and search, seed
// replay and -fuzztape.replay all log the same op count, with a panic
// after the post-op states, where no record carries it.
func TestReportOutsideOp(t *testing.T) {
	tests := []struct {
		mode    string
		phase   Phase
		panic   string
		message string
		ops     string // the logged op sequence, one line per op
	}{
		{"checkpanic", PhaseCheck, "string", "fuzztape: Check after inc panicked: boom",
			"op sequence (1 ops):\n\t0: inc => 0\n\tCheck after inc (panicked: boom)\n"},
		{"initpanic", PhaseInit, "string", "fuzztape: Init panicked: boom",
			"op sequence (0 ops):\n\tInit (panicked: boom)\n"},
		{"initfail", PhaseInit, "", "no system",
			"op sequence (0 ops)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			// The child indents each continuation line of a log message.
			want := strings.ReplaceAll(tt.ops, "\n\t", "\n        \t")
			check := func(source, out string) {
				t.Helper()
				if !strings.Contains(out, want) {
					t.Errorf("%s does not log op sequence %q:\n%s", source, tt.ops, out)
				}
				if n := strings.Count(out, "op sequence ("); n != 1 {
					t.Errorf("%s logs %d op sequences, want 1:\n%s", source, n, out)
				}
			}

			dir := t.TempDir()
			report := filepath.Join(t.TempDir(), "report.ndjson")
			out, ok := runReportChild(t, tt.mode, dir, "-fuzztape.seed=1", "-fuzztape.report="+report)
			if ok {
				t.Fatalf("failing machine passed:\n%s", out)
			}
			check("search", out)
			recs := readReport(t, report)
			if len(recs) != 1 {
				t.Fatalf("got %d records, want 1: %v", len(recs), recs)
			}
			rec := asFailure(t, recs[0])
			if rec.Phase != tt.phase || rec.Panic != tt.panic || rec.Message != tt.message {
				t.Errorf("record phase, panic, message = %q, %q, %q; want %q, %q, %q", rec.Phase, rec.Panic, rec.Message, tt.phase, tt.panic, tt.message)
			} else if rec.ShrunkFrom != 0 {
				t.Errorf("record shrunk_from = %d for a failure that did not shrink; want it omitted", rec.ShrunkFrom)
			}

			out, ok = runReportChild(t, tt.mode, dir, "-fuzztape.seed=1")
			if ok {
				t.Fatalf("saved seed passed:\n%s", out)
			}
			check("seed replay", out)

			out, ok = runReportChild(t, tt.mode, t.TempDir(), "-fuzztape.replay="+rec.Token)
			if ok {
				t.Fatalf("replay passed:\n%s", out)
			}
			check("-fuzztape.replay", out)
		})
	}
}
