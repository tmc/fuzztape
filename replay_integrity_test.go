package fuzztape

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestReplayIntegrityRerunSubtests(t *testing.T) {
	tests := []struct {
		name    string
		wantRun string
		wantPkg string
	}{
		{"TestX", `'^TestX$'`, "github.com/tmc/fuzztape"},
		{"TestX/raft", `'^TestX$/^raft$'`, "github.com/tmc/fuzztape"},
		{"TestX/raft/case0007", `'^TestX$/^raft$'`, "github.com/tmc/fuzztape"},
		{"TestX/a/b/seed/fuzztape-abc", `'^TestX$/^a$/^b$'`, "github.com/tmc/fuzztape"},
		{"TestX/raft/replay", `'^TestX$/^raft$'`, "github.com/tmc/fuzztape"},
		{"TestX/a.b/c+d/case0001", `'^TestX$/^a\.b$/^c\+d$'`, "github.com/tmc/fuzztape"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSeed := rerun(tt.name, 42)
			if !strings.Contains(gotSeed, "-run "+tt.wantRun) {
				t.Errorf("rerun(%q) = %q, want -run %s", tt.name, gotSeed, tt.wantRun)
			}
			if !strings.Contains(gotSeed, tt.wantPkg) {
				t.Errorf("rerun(%q) = %q, want package %q", tt.name, gotSeed, tt.wantPkg)
			}
			gotReplay := rerunReplay(tt.name, 42, []byte{1, 2}, nil)
			if !strings.Contains(gotReplay, "-run "+tt.wantRun) {
				t.Errorf("rerunReplay(%q) = %q, want -run %s", tt.name, gotReplay, tt.wantRun)
			}
			if !strings.Contains(gotReplay, tt.wantPkg) {
				t.Errorf("rerunReplay(%q) = %q, want package %q", tt.name, gotReplay, tt.wantPkg)
			}
		})
	}
}

func TestReplayTokenLegacyAndIdentityRoundTrip(t *testing.T) {
	// Legacy flags==0 token decodes with empty testName and replays anywhere.
	legacy := encodeReplayToken(123, []byte{9, 8, 7})
	rt, err := parseReplayToken(legacy)
	if err != nil {
		t.Fatalf("decode legacy token: %v", err)
	}
	if rt.seed != 123 || rt.test != "" || string(rt.data) != string([]byte{9, 8, 7}) {
		t.Fatalf("legacy decode = (%d, %q, %x), want (123, \"\", 090807)", rt.seed, rt.test, rt.data)
	}

	// Identity-bearing token round-trips its stripped user test path.
	scoped := encodeReplayTokenFor("TestX/raft", 456, []byte{1, 2}, nil)
	rt, err = parseReplayToken(scoped)
	if err != nil {
		t.Fatalf("decode scoped token: %v", err)
	}
	if rt.seed != 456 || rt.test != "TestX/raft" || string(rt.data) != string([]byte{1, 2}) {
		t.Fatalf("scoped decode = (%d, %q, %x), want (456, \"TestX/raft\", 0102)", rt.seed, rt.test, rt.data)
	}
}

func TestReplayTokenIdentityMismatch(t *testing.T) {
	// Generate a token scoped to TestAlpha/raft via rerunReplay.
	cmd := rerunReplay("TestAlpha/raft/case0002", 99, []byte{1, 2, 3}, nil)
	idx := strings.Index(cmd, "-fuzztape.replay=")
	if idx < 0 {
		t.Fatalf("rerunReplay missing -fuzztape.replay=: %q", cmd)
	}
	tok := strings.TrimSpace(cmd[idx+len("-fuzztape.replay="):])

	// Replaying that token against a different subtest must fail loudly
	// without executing the machine.
	if os.Getenv("FUZZTAPE_IDENTITY_CHILD") == "1" {
		m := Machine[int]{
			MaxOps: 1,
			Init:   func(*T) int { return 0 },
			Ops:    []Op[int]{{Name: "nop", Apply: func(*T, int) {}}},
		}
		t.Run("other", func(t *testing.T) {
			m.Run(t, 10)
		})
		return
	}
	c := exec.Command(os.Args[0], "-test.v", "-test.run=^TestReplayTokenIdentityMismatch$/^other$", "-fuzztape.replay="+tok)
	c.Env = append(os.Environ(), "FUZZTAPE_IDENTITY_CHILD=1")
	out, err := c.CombinedOutput()
	if err == nil {
		t.Fatalf("replaying token for TestAlpha/raft against TestReplayTokenIdentityMismatch/other unexpectedly passed:\n%s", out)
	}
	if !strings.Contains(string(out), "replay token is for test") {
		t.Fatalf("expected mismatch error mentioning test identity, got:\n%s", out)
	}
}

// TestReplayIntegrityEndToEnd creates a scratch package with two subtest
// Machines (one with a planted bug, one clean), captures the printed replay
// command, runs it from ANOTHER working directory, and verifies:
//  1. Pasting the printed command from another directory reproduces the failure.
//  2. Pasting the same token against the other subtest fails loudly with a
//     test-identity mismatch error.
func TestReplayIntegrityEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test subprocesses")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	modDir := t.TempDir()
	otherDir := t.TempDir()
	subDir := filepath.Join(modDir, "subpkg")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goMod := "module example.com/replaye2e\n\ngo 1.26.0\n\nrequire github.com/tmc/fuzztape v0.5.0\n\nreplace github.com/tmc/fuzztape => " + wd + "\n"
	if err := os.WriteFile(filepath.Join(modDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package subpkg_test

import (
	"testing"
	"github.com/tmc/fuzztape"
)

func TestTwoMachines(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		m := fuzztape.Machine[int]{
			MaxOps: 4,
			Init:   func(*fuzztape.T) int { return 0 },
			Ops:    []fuzztape.Op[int]{{Name: "inc", Apply: func(_ *fuzztape.T, _ int) {}}},
		}
		m.Run(t, 20)
	})
	t.Run("buggy", func(t *testing.T) {
		m := fuzztape.Machine[*int]{
			MaxOps: 4,
			Init:   func(*fuzztape.T) *int { n := 0; return &n },
			Ops: []fuzztape.Op[*int]{{Name: "inc", Apply: func(ft *fuzztape.T, n *int) {
				*n++
				if *n == 2 {
					ft.Fatalf("planted boom at 2")
				}
			}}},
		}
		m.Run(t, 50)
	})
}
`
	if err := os.WriteFile(filepath.Join(subDir, "e2e_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Run failing test and capture printed replay command.
	cmd := exec.Command("go", "test", "-v", "./subpkg")
	cmd.Dir = modDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected buggy subtest to fail, but passed:\n%s", out)
	}
	re := regexp.MustCompile(`fuzztape: replay: (go test [^\n]+)`)
	m := re.FindStringSubmatch(string(out))
	if m == nil {
		t.Fatalf("missing replay line in output:\n%s", out)
	}
	replayLine := strings.TrimSpace(m[1])
	t.Logf("printed replay command: %s", replayLine)

	// 2. Run the printed replay command from a DIFFERENT directory inside the module
	// (simulating pasting from repo root or sibling directory).
	// Strip single quotes around -run pattern for exec.Command args.
	args := splitShellLine(replayLine)
	if len(args) < 2 || args[0] != "go" || args[1] != "test" {
		t.Fatalf("unexpected replay command %q", replayLine)
	}
	rcmd := exec.Command(args[0], args[1:]...)
	rcmd.Dir = modDir // different directory than subpkg!
	rcmd.Env = append(os.Environ(), "GOWORK=off")
	rout, rerr := rcmd.CombinedOutput()
	if rerr == nil || !strings.Contains(string(rout), "planted boom at 2") {
		t.Fatalf("pasted replay command from modDir did not reproduce planted boom:\n%s", rout)
	}
	_ = otherDir

	// 3. Extract token and replay it against the "clean" subtest: must fail loudly!
	tokRe := regexp.MustCompile(`-fuzztape\.replay=(ft1_[A-Za-z0-9_-]+)`)
	tm := tokRe.FindStringSubmatch(replayLine)
	if tm == nil {
		t.Fatalf("missing token in %q", replayLine)
	}
	wrong := exec.Command("go", "test", "-v", "example.com/replaye2e/subpkg", "-run", "^TestTwoMachines$/^clean$", "-fuzztape.replay="+tm[1])
	wrong.Dir = modDir
	wrong.Env = append(os.Environ(), "GOWORK=off")
	wout, werr := wrong.CombinedOutput()
	if werr == nil {
		t.Fatalf("replaying buggy token against clean subtest unexpectedly passed:\n%s", wout)
	}
	if !strings.Contains(string(wout), "replay token is for test") {
		t.Fatalf("expected identity mismatch error on clean subtest, got:\n%s", wout)
	}
}

func splitShellLine(s string) []string {
	var args []string
	var cur strings.Builder
	inSingle := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' {
			inSingle = !inSingle
			continue
		}
		if c == ' ' && !inSingle {
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}
