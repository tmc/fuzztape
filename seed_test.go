package fuzztape

import (
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSeedValue(t *testing.T) {
	derived := func(name string) int64 {
		h := fnv.New64a()
		h.Write([]byte(name))
		return int64(h.Sum64())
	}
	tests := []struct {
		arg     string // "" leaves the flag unset
		name    string
		want    int64 // ignored for a clock seed
		clock   bool
		wantErr bool
	}{
		{"", "TestA", 0, true, false},
		{"random", "TestA", 0, true, false},
		{"name", "TestA", derived("TestA"), false, false},
		{"name", "TestA/sub", derived("TestA/sub"), false, false},
		{"0", "TestA", 0, false, false},
		{"-7", "TestA", -7, false, false},
		{"12345", "TestB", 12345, false, false},
		{"1.5", "TestA", 0, false, true},
		{"on", "TestA", 0, false, true},
	}
	for _, tt := range tests {
		var v seedValue
		if tt.arg != "" {
			err := v.Set(tt.arg)
			if (err != nil) != tt.wantErr {
				t.Errorf("Set(%q) error = %v, want error %v", tt.arg, err, tt.wantErr)
			}
			if err != nil {
				continue
			}
		}
		got := v.seed(tt.name)
		if tt.clock {
			// A clock seed is a recent UnixNano, not the name's hash.
			if now := time.Now().UnixNano(); got > now || got < now-int64(time.Minute) || got == derived(tt.name) {
				t.Errorf("flag %q: seed(%q) = %d, want the clock near %d", tt.arg, tt.name, got, now)
			}
		} else if got != tt.want {
			t.Errorf("flag %q: seed(%q) = %d, want %d", tt.arg, tt.name, got, tt.want)
		}
		if tt.arg != "" && v.String() != tt.arg {
			t.Errorf("String() = %q after Set(%q)", v.String(), tt.arg)
		}
	}
	if derived("TestA") == derived("TestB") {
		t.Errorf("tests TestA and TestB derive the same seed")
	}
}

func TestRerun(t *testing.T) {
	tests := []struct {
		name    string
		seed    int64
		wantRun string
		wantFlg string
	}{
		{"TestA", 5, `'^TestA$'`, "-fuzztape.seed=5"},
		{"TestA/sub/case0003", -3, `'^TestA$/^sub$'`, "-fuzztape.seed=-3"},
		{"TestA#01", 0, `'^TestA#01$'`, "-fuzztape.seed=0"},
		{"TestA.x+", 1, `'^TestA\.x\+$'`, "-fuzztape.seed=1"},
	}
	for _, tt := range tests {
		got := rerun(tt.name, tt.seed)
		if !strings.Contains(got, "github.com/tmc/fuzztape") || !strings.Contains(got, "-run "+tt.wantRun) || !strings.HasSuffix(got, " "+tt.wantFlg) {
			t.Errorf("rerun(%q, %d) = %q, want pkg + -run %s + %s", tt.name, tt.seed, got, tt.wantRun, tt.wantFlg)
		}
	}
}

// seedMachine fails about one case in thirty, at a case its seed
// decides.
var seedMachine = Machine[*int]{
	Init: func(t *T) *int { n := int(t.Byte()); return &n },
	Ops:  []Op[*int]{{Name: "nop", Apply: func(*T, *int) {}}},
	Check: func(t *T, n *int) {
		if *n < 8 {
			t.Fatalf("low first byte %d", *n)
		}
	},
}

// TestSeedRuns checks the seed a child Run logs and the case it fails
// at: fresh on every run by default, the same on every run with
// -fuzztape.seed=name, and reproduced by the command the log line gives.
func TestSeedRuns(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" && os.Getenv("FUZZTAPE_SEEDRUN") == "1" {
		t.Chdir(t.TempDir())
		seedMachine.Run(t, 1000)
		return
	}
	seedRE := regexp.MustCompile(`fuzztape: seed (-?\d+) \(rerun: go test [^\n]*-run '\^TestSeedRuns\$' -fuzztape.seed=(-?\d+)\)`)
	caseRE := regexp.MustCompile(`--- FAIL: TestSeedRuns/(case\d+)`)
	run := func(args ...string) (seed int64, failed string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run", "^TestSeedRuns$", "-test.v"}, args...)...)
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_SEEDRUN=1")
		b, _ := cmd.CombinedOutput()
		out := string(b)
		m := seedRE.FindStringSubmatch(out)
		c := caseRE.FindStringSubmatch(out)
		if m == nil || c == nil || m[1] != m[2] {
			t.Fatalf("child output lacks a seed line with its rerun command, or a failing case:\n%s", out)
		}
		seed, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return seed, c[1]
	}

	r1, case1 := run()
	r2, _ := run()
	if r1 == r2 {
		t.Errorf("unset flag: two runs used seed %d; want a fresh one each run", r1)
	}
	seed, c := run("-fuzztape.seed=" + strconv.FormatInt(r1, 10))
	if seed != r1 || c != case1 {
		t.Errorf("-fuzztape.seed=%d: seed %d, failed at %s; want seed %d, failed at %s", r1, seed, c, r1, case1)
	}
	want := seedValue{name: true}
	wantSeed := want.seed("TestSeedRuns")
	n1, nc1 := run("-fuzztape.seed=name")
	n2, nc2 := run("-fuzztape.seed=name")
	if n1 != wantSeed || n2 != wantSeed || nc1 != nc2 {
		t.Errorf("-fuzztape.seed=name: seeds %d, %d, failed at %s, %s; want seed %d both times and one case",
			n1, n2, nc1, nc2, wantSeed)
	}
}

// TestSeedOutsideGoTest checks that FUZZTAPE_SEED pins the cases of a
// Run in a program that is not a go test binary, such as one calling
// testing.Main, where -fuzztape.seed is not registered: two runs with
// one seed draw the same values, and another seed draws others.
func TestSeedOutsideGoTest(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	bin := filepath.Join(t.TempDir(), "seedrun")
	if out, err := exec.Command("go", "build", "-o", bin, "./internal/guidetest/seedrun").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	hash := func(seed string) string {
		t.Helper()
		cmd := exec.Command(bin, "-test.v")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "FUZZTAPE_SEED="+seed)
		out, err := cmd.CombinedOutput()
		h := regexp.MustCompile(`hash [0-9a-f]+`).Find(out)
		if err != nil || h == nil {
			t.Fatalf("FUZZTAPE_SEED=%s seedrun: %v\n%s", seed, err, out)
		}
		if want := "fuzztape: seed " + seed + " (rerun: FUZZTAPE_SEED=" + seed + " "; !strings.Contains(string(out), want) {
			t.Errorf("FUZZTAPE_SEED=%s: output lacks %q:\n%s", seed, want, out)
		}
		return string(h)
	}
	a, b, c := hash("42"), hash("42"), hash("43")
	if a != b {
		t.Errorf("two runs with FUZZTAPE_SEED=42 drew %s and %s", a, b)
	}
	if a == c {
		t.Errorf("FUZZTAPE_SEED=42 and 43 both drew %s", a)
	}
}
