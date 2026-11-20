package extcoverage_test

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/tmc/fuzztape/exp/extcoverage"
)

// ladderTest is a fuzz target whose only route to its failure is a
// four-step byte ladder that Go's coverage cannot see: the ladder is a
// table lookup with no branch, so every input runs the same Go blocks
// whatever rung it reaches. The rung counts are the "foreign"
// coverage, and the provider either reports them or reports zeros.
const ladderTest = `package ladder

import "testing"

// next[phase][b] is the rung after reading b on rung phase: the
// right byte climbs one rung, any other falls back to the bottom.
var next = func() (t [6][256]uint8) {
	key := [5]byte{1, 2, 3, 4, 5}
	for p := range 5 {
		t[p][key[p]] = uint8(p + 1)
	}
	t[5] = t[0]
	return t
}()

// seven[b] is 1 for b == 7, a test without a branch.
var seven = [256]uint8{7: 1}

func FuzzLadder(f *testing.F) {
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, data []byte) {
		var counts [8]byte
		var phase, top uint8
		for _, b := range data {
			phase = next[phase][b]
			top = max(top, phase)
			// Rung 0 is every input's starting point; counting it
			// would make input length a coverage signal.
			counts[phase] = uint8(min(int(counts[phase])+int(phase), 255))
		}
		mark := func() {
			in := counts[:]
			if zero {
				in = make([]byte, 8)
			}
			if err := ladderCoverage.Mark(ladderCoverage.Layout(), in); err != nil {
				t.Fatal(err)
			}
		}
		if late {
			t.Cleanup(mark)
		} else {
			mark()
		}
		if top == 4 {
			t.Fatalf("reached the top of the ladder")
		}
	})
}

// FuzzBuckets reports one foreign counter, the number of sevens in the
// input. Only its hit count varies, so only the count's bucket can
// tell inputs apart.
func FuzzBuckets(f *testing.F) {
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, data []byte) {
		var counts [8]byte
		for _, b := range data {
			counts[7] = uint8(min(int(counts[7])+int(seven[b]), 255))
		}
		mark := func() {
			in := counts[:]
			if zero {
				in = make([]byte, 8)
			}
			if err := ladderCoverage.Mark(ladderCoverage.Layout(), in); err != nil {
				t.Fatal(err)
			}
		}
		if late {
			t.Cleanup(mark)
		} else {
			mark()
		}
	})
}
`

// TestEngineSeesForeignCoverage runs go test -fuzz three times at the
// same budget: once with the provider reporting its counts, once
// reporting zeros through the same table, and once reporting its
// counts from a testing.T cleanup, after the engine has taken its
// snapshot. Only the fed run can climb the ladder or retain inputs with
// more sevens; the late run must look like zeros, or the package doc's
// rule on when to feed is wrong.
func TestEngineSeesForeignCoverage(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test -fuzz")
	}
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, arm := range []struct {
		name string
		zero bool
		late bool
		// Bounds on the retained corpus's ladder height and on its
		// largest count of sevens.
		//
		// Measured over 20 runs per arm as this test runs them
		// (100000x, minimization on): fed sevens 16 in 10 runs, 8 in
		// 5, 7 in 1, 4 in 4, and once 2 in an earlier run; fed height
		// 1 in 13, 2 in 7; zeros 0 and 0 in all 20. The zeros are not
		// luck: the minimizer rewrites every byte coverage does not
		// need to '0', so an arm that feeds no counts keeps no byte 7
		// and no rung byte. A fed run falls below 1 only if no input
		// holding a 7 (or a 1) is generated in 100000 executions. So
		// the bounds sit at 1 and 0, which separates the arms with a
		// false-fail rate far below 1%; the old fed minimum of 4
		// failed about one run in 20.
		minHeight, maxHeight int
		minSevens, maxSevens int
	}{
		{"fed", false, false, 1, 4, 1, 255},
		{"zeros", true, false, 0, 0, 0, 0},
		{"late", false, true, 0, 0, 0, 0},
	} {
		t.Run(arm.name, func(t *testing.T) {
			// The engine caches its corpus by package path, so a
			// fresh path keeps each run from inheriting another's.
			suffix := make([]byte, 8)
			rand.Read(suffix)
			mod := "example.com/ladder" + hex.EncodeToString(suffix)
			dir := t.TempDir()
			write := func(name, text string) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o666); err != nil {
					t.Fatal(err)
				}
			}
			write("go.mod", "module "+mod+"\n\ngo 1.26\n\nrequire github.com/tmc/fuzztape v0.0.0\n\nreplace github.com/tmc/fuzztape => "+root+"\n")
			write("ladder_test.go", ladderTest)
			write("zero_test.go", "package ladder\n\nconst (\n\tzero = "+strconv.FormatBool(arm.zero)+"\n\tlate = "+strconv.FormatBool(arm.late)+"\n)\n")
			var buf bytes.Buffer
			l := extcoverage.Layout{Counters: 8, Digest: "test"}
			if err := extcoverage.Generate(&buf, "ladder", "ladderCoverage", l, &extcoverage.GenerateOptions{Command: []string{"test"}}); err != nil {
				t.Fatal(err)
			}
			write("zcoverage_test.go", buf.String())
			cache := fuzzCache(t, gocmd, mod)
			t.Cleanup(func() { os.RemoveAll(cache) })

			for _, target := range []string{"FuzzLadder", "FuzzBuckets"} {
				cmd := exec.Command(gocmd, "test", "-run=^$", "-fuzz=^"+target+"$", "-fuzztime=100000x", "-parallel=1", ".")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GODEBUG=fuzzseed=1")
				out, err := cmd.CombinedOutput()
				if err != nil && !strings.Contains(string(out), "reached the top of the ladder") {
					t.Fatalf("go test -fuzz=%s: %v\n%s", target, err, out)
				}
			}
			// Measures of the retained corpus are graded where
			// finding the top is one bit: they show how far the
			// engine's own corpus got.
			h := maxOver(t, filepath.Join(cache, "FuzzLadder"), height)
			n := maxOver(t, filepath.Join(cache, "FuzzBuckets"), func(b []byte) int { return bytes.Count(b, []byte{7}) })
			t.Logf("retained ladder height %d, most sevens %d", h, n)
			if h < arm.minHeight || h > arm.maxHeight {
				t.Errorf("height = %d, want in [%d, %d]", h, arm.minHeight, arm.maxHeight)
			}
			if n < arm.minSevens || n > arm.maxSevens {
				t.Errorf("sevens = %d, want in [%d, %d]", n, arm.minSevens, arm.maxSevens)
			}
		})
	}
}

// maxOver returns the largest f over the corpus files in dir.
func maxOver(t *testing.T, dir string, f func([]byte) int) int {
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	best := 0
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		_, v, ok := strings.Cut(string(b), "[]byte(")
		if !ok {
			t.Fatalf("%s: not a []byte corpus file", name)
		}
		s, err := strconv.Unquote(strings.TrimSuffix(strings.TrimSpace(v), ")"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		best = max(best, f([]byte(s)))
	}
	return best
}

// height returns the highest rung of the ladder b reaches.
func height(b []byte) int {
	key := []byte{1, 2, 3, 4}
	phase, best := 0, 0
	for _, c := range b {
		if phase < len(key) && c == key[phase] {
			phase++
		} else {
			phase = 0
		}
		best = max(best, phase)
	}
	return best
}

// fuzzCache returns the directory the engine keeps mod's corpus in.
func fuzzCache(t *testing.T, gocmd, mod string) string {
	out, err := exec.Command(gocmd, "env", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOCACHE: %v", err)
	}
	cache := strings.TrimSpace(string(out))
	if cache == "" || cache == "off" {
		t.Skip("no build cache")
	}
	return filepath.Join(cache, "fuzz", mod)
}
