package fuzztape

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
)

func names(ss ...string) []Record {
	r := make([]Record, len(ss))
	for i, s := range ss {
		r[i] = Record{Name: s}
	}
	return r
}

func nopOps(spec ...string) []Op[int] {
	ops := make([]Op[int], len(spec))
	for i, s := range spec {
		name, w, _ := strings.Cut(s, "*")
		ops[i] = Op[int]{Name: name, Apply: func(*T, int) {}}
		if w != "" {
			ops[i].Weight = int(w[0] - '0')
		}
	}
	return ops
}

func TestReplayTokenTraceRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		test string
		tr   *replayTrace
	}{
		{"no_trace", "TestX", nil},
		{"empty_trace", "", &replayTrace{table: 1, tableLen: 0, ops: []string{}}},
		{"repeated_names", "TestX/sub", &replayTrace{table: 0xfeedface, tableLen: 3, ops: []string{"push", "push", "pop", "push", ""}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := []byte{1, 2, 3}
			rt, err := parseReplayToken(encodeReplayTokenFor(tt.test, 9, data, tt.tr))
			if err != nil {
				t.Fatal(err)
			}
			if rt.seed != 9 || rt.test != tt.test || !bytes.Equal(rt.data, data) {
				t.Errorf("decoded (%d, %q, %x), want (9, %q, %x)", rt.seed, rt.test, rt.data, tt.test, data)
			}
			if (rt.trace == nil) != (tt.tr == nil) {
				t.Fatalf("trace = %+v, want %+v", rt.trace, tt.tr)
			}
			if tt.tr != nil && (rt.trace.table != tt.tr.table || rt.trace.tableLen != tt.tr.tableLen || strings.Join(rt.trace.ops, ",") != strings.Join(tt.tr.ops, ",")) {
				t.Errorf("trace = %+v, want %+v", rt.trace, tt.tr)
			}
		})
	}
}

func TestReplayTokenTraceCorruption(t *testing.T) {
	section := func(b []byte) string {
		var buf []byte
		buf = append(buf, replayTokenVersion, replayFlagTrace)
		buf = binary.BigEndian.AppendUint64(buf, 0)
		buf = append(buf, b...)
		buf = append(buf, 0) // empty data
		buf = binary.BigEndian.AppendUint32(buf, crc32.Checksum(buf, replayTokenCRC))
		return replayTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
	}
	table := make([]byte, 8)
	tests := []struct {
		name    string
		tok     string
		wantSub string
	}{
		{"short_table_hash", section([]byte{1, 2, 3}), "invalid trace"},
		{"name_past_end", section(append(table, 0, 1, 50, 'a')), "invalid trace"},
		{"op_index_out_of_range", section(append(table, 1, 1, 1, 'a', 1, 1)), "invalid trace"},
		{"unknown_flag_bit_2", buildRawToken(1, 1<<2, 1, 2, []byte{1, 2}), "unsupported flags 0x04"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := DecodeReplayToken(tt.tok)
			if err == nil || !strings.Contains(err.Error(), tt.wantSub) {
				t.Errorf("DecodeReplayToken(%q) error = %v, want %q", tt.tok, err, tt.wantSub)
			}
		})
	}
}

func TestCheckReplayTrace(t *testing.T) {
	made := []Op[int](nopOps("push", "pop", "peek", "clear"))
	tr := newReplayTrace(made, names("push", "push", "pop"))
	tests := []struct {
		name     string
		ops      []Op[int]
		got      []Record
		wantErr  string // substring; "" for no error
		wantNote string // substring; "" for no note
	}{
		{"same", made, names("push", "push", "pop"), "", ""},
		{"longer_after_fix", made, names("push", "push", "pop", "clear"), "", ""},
		{"shorter", made, names("push", "push"), "selected 2 [push push]; the op table is unchanged", ""},
		{"same_table_other_ops", made, names("push", "push", "clear"), "replayed a different sequence", ""},
		{"reordered", nopOps("push", "clear", "peek", "pop"), names("push", "push", "clear"), "the token selected 3 ops [push push pop]", "reordered"},
		{"renamed", nopOps("push", "popv", "peek", "clear"), names("push", "push", "popv"), "replayed a different sequence", `no op named "pop"`},
		{"reweighted_same_ops", nopOps("push*3", "pop", "peek", "clear"), names("push", "push", "pop"), "", "(4 ops then, 4 now)"},
		{"weight_0_is_1", nopOps("push*0", "pop*1", "peek", "clear"), names("push", "push", "pop"), "", ""},
		{"added", nopOps("push", "pop", "peek", "clear", "dup"), names("push", "push", "pop"), "", "(4 ops then, 5 now)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			note, err := checkReplayTrace(tr, tt.ops, tt.got)
			switch {
			case tt.wantErr == "":
				if err != nil {
					t.Errorf("err = %v, want nil", err)
				}
			case err == nil || !strings.Contains(err.Error(), tt.wantErr):
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			case !strings.HasPrefix(err.Error(), "fuzztape: replay token incompatible: "):
				t.Errorf("err = %v, want the fixed prefix", err)
			}
			if tt.wantNote == "" && note != "" || !strings.Contains(note, tt.wantNote) {
				t.Errorf("note = %q, want %q", note, tt.wantNote)
			}
			if err != nil && note != "" && !strings.Contains(err.Error(), note) {
				t.Errorf("err = %v, want it to carry the note %q", err, note)
			}
		})
	}
}

// traceMachine fails when its counter reaches 2. mode edits it the way
// code changes between making a token and replaying it.
func traceMachine(mode string) Machine[*int] {
	inc := Op[*int]{Name: "inc", Apply: func(_ *T, n *int) { *n++ }}
	dec := Op[*int]{Name: "dec", Apply: func(_ *T, n *int) { *n-- }}
	nop := Op[*int]{Name: "nop", Apply: func(*T, *int) {}}
	ops := []Op[*int]{inc, dec, nop}
	switch mode {
	case "reorder":
		ops = []Op[*int]{nop, inc, dec}
	case "rename":
		ops[0].Name = "incr"
	case "reweight":
		ops[1] = dec.WithWeight(3)
	}
	return Machine[*int]{
		Init: func(*T) *int { return new(int) },
		Ops:  ops,
		Check: func(t *T, n *int) {
			if *n == 2 && mode != "fixed" {
				t.Fatalf("counter reached 2")
			}
		},
	}
}

func TestReplayTokenTrace(t *testing.T) {
	if mode := os.Getenv("FUZZTAPE_TRACE_CHILD"); mode != "" {
		t.Chdir(t.TempDir())
		traceMachine(mode).Run(t, 10)
		return
	}
	// Selector byte 0 picks the first enabled op: inc, inc fails, and the
	// trailing 1 would pick dec once the failure no longer ends the run.
	data := []byte{0, 0, 1}
	tok := traceMachine("").EncodeReplayToken("TestReplayTokenTrace/case0003", data)
	test, got, err := DecodeReplayToken(tok)
	if err != nil || test != "TestReplayTokenTrace" || !bytes.Equal(got, data) {
		t.Fatalf("DecodeReplayToken = %q, %x, %v; want TestReplayTokenTrace, %x", test, got, err, data)
	}
	tests := []struct {
		mode     string
		wantPass bool
		want     []string
	}{
		{"unchanged", false, []string{"counter reached 2", "replay verified: selected the token's 2 ops"}},
		{"fixed", true, []string{"replay verified: selected the token's 2 ops"}},
		{"reweight", false, []string{"counter reached 2", "op table changed", "replay verified"}},
		{"reorder", false, []string{"replay token incompatible: replayed a different sequence: the token selected 2 ops [inc inc], this code selected 3 [nop nop inc]"}},
		{"rename", false, []string{"replay token incompatible", `no op named "inc"`}},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestReplayTokenTrace$", "-test.v", "-fuzztape.replay="+tok)
			cmd.Env = append(os.Environ(), "FUZZTAPE_TRACE_CHILD="+tt.mode)
			out, err := cmd.CombinedOutput()
			if pass := err == nil; pass != tt.wantPass {
				t.Errorf("passed = %v, want %v", pass, tt.wantPass)
			}
			for _, w := range tt.want {
				if !strings.Contains(string(out), w) {
					t.Errorf("output missing %q", w)
				}
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}

// TestReplayTokenOldFormats replays tokens minted by earlier fuzztape
// revisions, not by today's encoder: an early draft (flags 0) and a later
// revision that added only the test name (flags 0x01). Both carry no
// trace and replay unverified.
func TestReplayTokenOldFormats(t *testing.T) {
	if os.Getenv("FUZZTAPE_OLD_TOKEN_CHILD") != "" {
		t.Chdir(t.TempDir())
		var executions int
		replayCounterMachine(&executions, os.Getenv("FUZZTAPE_OLD_TOKEN_CHILD") == "fixed").Run(t, 10)
		return
	}
	tests := []struct{ name, tok, test string }{
		{"unnamed", "ft1_AQABI0VniavN7wQAAgAC9kq1RA", ""},
		{"testname", "ft1_AQEBI0VniavN7xlUZXN0UmVwbGF5VG9rZW5PbGRGb3JtYXRzBAACAAKsI4vD", "TestReplayTokenOldFormats"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			test, data, err := DecodeReplayToken(tt.tok)
			if err != nil || test != tt.test || !bytes.Equal(data, []byte{0, 2, 0, 2}) {
				t.Fatalf("DecodeReplayToken = %q, %x, %v; want %q, 00020002", test, data, err, tt.test)
			}
			for _, mode := range []string{"failing", "fixed"} {
				cmd := exec.Command(os.Args[0], "-test.run=^TestReplayTokenOldFormats$", "-test.v", "-fuzztape.replay="+tt.tok)
				cmd.Env = append(os.Environ(), "FUZZTAPE_OLD_TOKEN_CHILD="+mode)
				out, err := cmd.CombinedOutput()
				if (err == nil) != (mode == "fixed") || mode == "failing" && !strings.Contains(string(out), "sum reached 6") {
					t.Errorf("%s replay: err = %v\n%s", mode, err, out)
				}
				if !strings.Contains(string(out), "replay not verified") {
					t.Errorf("%s replay: output missing %q\n%s", mode, "replay not verified", out)
				}
			}
		})
	}
}

// TestFuzzReplayToken checks that a failing Machine.Fuzz input logs a
// replay command, and that the command reproduces the failure once the
// saved input it came from is gone.
func TestFuzzReplayToken(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test subprocesses")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/fuzzreplay\n\ngo 1.26.0\n\nrequire github.com/tmc/fuzztape v0.5.0\n\nreplace github.com/tmc/fuzztape => "+wd+"\n")
	write("f_test.go", `package f

import (
	"testing"

	"github.com/tmc/fuzztape"
)

func FuzzCounter(f *testing.F) {
	fuzztape.Machine[*int]{
		Init: func(*fuzztape.T) *int { return new(int) },
		Ops: []fuzztape.Op[*int]{
			{Name: "inc", Apply: func(_ *fuzztape.T, n *int) { *n++ }},
			{Name: "nop", Apply: func(*fuzztape.T, *int) {}},
		},
		Check: func(t *fuzztape.T, n *int) {
			if *n == 2 {
				t.Fatalf("planted: counter reached 2")
			}
		},
	}.Fuzz(f)
}
`)
	// A failing input, as go test -fuzz would have saved it.
	write("testdata/fuzz/FuzzCounter/crash", "go test fuzz v1\n[]byte(\"\\x00\\x01\\x00\")\n")
	goTest := func(args ...string) (string, error) {
		cmd := exec.Command("go", append([]string{"test", "-count=1"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := goTest("-run=^FuzzCounter$", ".")
	if err == nil || !strings.Contains(out, "planted: counter reached 2") {
		t.Fatalf("saved input did not fail:\n%s", out)
	}
	m := regexp.MustCompile(`fuzztape: replay: go test (\S+) -run '\^FuzzCounter\$' -fuzztape.replay=(ft1_[A-Za-z0-9_-]+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no replay command logged:\n%s", out)
	}
	// With the saved input still present, the token's input is in the
	// seed corpus twice, and must run once.
	out, err = goTest("-v", "-run=^FuzzCounter$", m[1], "-fuzztape.replay="+m[2])
	if err == nil || strings.Count(out, "fuzztape: replaying token") != 1 {
		t.Fatalf("replay with the saved input present did not run the input exactly once:\n%s", out)
	}
	other := (Machine[int]{Init: func(*T) int { return 0 }, Ops: []Op[int]{{Name: "x", Apply: func(*T, int) {}}}}).EncodeReplayToken("FuzzOther", []byte{0})
	if out, err := goTest("-run=^FuzzCounter$", m[1], "-fuzztape.replay="+other); err == nil || !strings.Contains(out, "replay token is for test FuzzOther, not FuzzCounter") {
		t.Fatalf("token for another target did not fail with an identity error:\n%s", out)
	}
	if err := os.RemoveAll(filepath.Join(dir, "testdata")); err != nil {
		t.Fatal(err)
	}
	if out, err := goTest("-run=^FuzzCounter$", m[1]); err != nil {
		t.Fatalf("without the saved input the target fails anyway, so the replay proves nothing:\n%s", out)
	}
	out, err = goTest("-v", "-run=^FuzzCounter$", m[1], "-fuzztape.replay="+m[2])
	if err == nil || !strings.Contains(out, "planted: counter reached 2") || !strings.Contains(out, "replay verified: selected the token's 3 ops") {
		t.Fatalf("replay command did not reproduce the verified failure:\n%s", out)
	}
}

func TestEncodeReplayTokenBubble(t *testing.T) {
	m := Machine[int]{Bubble: true, Init: func(*T) int { return 0 }, Ops: []Op[int]{{Name: "x", Apply: func(*T, int) {}}}}
	trace := func(tok string) *replayTrace {
		t.Helper()
		rt, err := parseReplayToken(tok)
		if err != nil {
			t.Fatal(err)
		}
		return rt.trace
	}
	if tr := trace(m.EncodeReplayToken("TestX", []byte{0})); tr != nil {
		t.Errorf("outside a bubble: trace = %+v, want none", tr)
	}
	synctest.Test(t, func(t *testing.T) {
		if tr := trace(m.EncodeReplayToken("TestX", []byte{0})); tr == nil || strings.Join(tr.ops, " ") != "x" {
			t.Errorf("inside a bubble: trace = %+v, want [x]", tr)
		}
	})
}

// TestEncodeTokenFromRecordsZeroOps checks that a failure before any op,
// in Init, gets a token whose trace records zero ops, so that its replay
// is verified like any other, not run unverified.
func TestEncodeTokenFromRecordsZeroOps(t *testing.T) {
	ops := []Op[*int]{{Name: "inc", Apply: func(_ *T, n *int) { *n++ }}}
	tok := encodeTokenFromRecords("TestInit", 0, []byte{1}, ops, nil)
	rt, err := parseReplayToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	if rt.trace == nil || len(rt.trace.ops) != 0 {
		t.Fatalf("trace = %+v, want one with zero ops", rt.trace)
	}
}
