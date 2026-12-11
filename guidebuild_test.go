package fuzztape

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/tmc/fuzztape/internal/cmpoverlay"
)

// These tests build internal/guidetest with -d=libfuzzer, the way a user
// turns guidance on, and run its tests as children.

const guidetest = "github.com/tmc/fuzztape/internal/guidetest"

// buildGuidetest compiles internal/guidetest's tests with the given go
// test flags and returns the binary. It skips on a toolchain past the
// edge-counter ceiling, where TestSancovCeiling fails instead and
// TestGuidancePastCeiling checks the unguided run.
func buildGuidetest(t *testing.T, flags ...string) string {
	t.Helper()
	if !sancovLinked {
		t.Skipf("fuzztape reads no edge counters on %s", runtime.Version())
	}
	return compileGuidetest(t, flags...)
}

func compileGuidetest(t *testing.T, flags ...string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a test binary")
	}
	bin := filepath.Join(t.TempDir(), "guidetest.test")
	args := append([]string{"test", "-p", "2", "-c", "-o", bin}, flags...)
	cmd := exec.Command("go", append(args, "./internal/guidetest")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(cmd.Args[1:], " "), err, out)
	}
	return bin
}

// runGuidetest runs the test named run in bin, in dir, and returns its
// output and whether it passed.
func runGuidetest(t *testing.T, bin, dir, run string) (string, bool) {
	t.Helper()
	cmd := exec.Command(bin, "-test.run=^"+run+"$", "-test.v", "-fuzztape.seed=1")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "FUZZTAPE_GUIDETEST=1")
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// TestGuidanceRequestedButEmpty checks the inlining trap: instrumenting
// only the system under test, whose code the compiler inlines into the
// uninstrumented test package, links no counters at all. Run must say so
// rather than run unguided in silence.
func TestGuidanceRequestedButEmpty(t *testing.T) {
	bin := buildGuidetest(t, "-gcflags="+guidetest+"/sut=-d=libfuzzer")
	out, _ := runGuidetest(t, bin, t.TempDir(), "TestLock")
	if !strings.Contains(out, "fuzztape: built with -gcflags="+guidetest+"/sut=-d=libfuzzer, but no edge counters are linked") {
		t.Fatalf("no requested-but-empty line; output:\n%s", out)
	}
	if strings.Contains(out, ", guided (") {
		t.Fatalf("Run claims guidance with no counters; output:\n%s", out)
	}
}

// TestGuidancePastCeiling checks that on a toolchain past the
// edge-counter ceiling a -d=libfuzzer build still links, and its Run
// says why it runs unguided.
func TestGuidancePastCeiling(t *testing.T) {
	if sancovLinked {
		t.Skipf("fuzztape reads edge counters on %s", runtime.Version())
	}
	bin := compileGuidetest(t, "-gcflags="+guidetest+"/...=-d=libfuzzer")
	out, _ := runGuidetest(t, bin, t.TempDir(), "TestLock")
	if !strings.Contains(out, "fuzztape: built with -d=libfuzzer, but this fuzztape reads edge counters only on") ||
		!strings.Contains(out, "; running unguided") {
		t.Fatalf("no past-ceiling line; output:\n%s", out)
	}
	if strings.Contains(out, ", guided (") {
		t.Fatalf("Run claims guidance past the ceiling; output:\n%s", out)
	}
}

// TestGuidanceEngineNotInstrumented checks that a build instrumenting
// everything, fuzztape's own search included, runs unguided and says why:
// otherwise guidance would chase the search's own coverage.
func TestGuidanceEngineNotInstrumented(t *testing.T) {
	bin := buildGuidetest(t, "-gcflags=all=-d=libfuzzer")
	out, _ := runGuidetest(t, bin, t.TempDir(), "TestLock")
	if !strings.Contains(out, "fuzztape: fuzztape's own code is instrumented (-gcflags=all=-d=libfuzzer)") {
		t.Fatalf("no self-instrumentation line; output:\n%s", out)
	}
	if strings.Contains(out, ", guided (") {
		t.Fatalf("Run guided by its own counters; output:\n%s", out)
	}
}

// TestGuidedFailureReplaysPlain checks that guidance changes only which
// inputs Run tries: a failure a guided build finds and saves replays,
// with the same message, in a plain build, which reads no counters.
// It also runs two guided Runs at once there, one of which must fall
// back to unguided.
func TestGuidedFailureReplaysPlain(t *testing.T) {
	guided := buildGuidetest(t, "-gcflags="+guidetest+"/...=-d=libfuzzer")
	dir := t.TempDir()
	out, ok := runGuidetest(t, guided, dir, "TestLock")
	if ok || !strings.Contains(out, ", guided (sancov ") {
		t.Fatalf("guided child passed or ran unguided; want a guided failure; output:\n%s", out)
	}
	saved := regexp.MustCompile(`saved failing input to (\S+)`).FindStringSubmatch(out)
	if saved == nil {
		t.Fatalf("guided child saved no input; output:\n%s", out)
	}

	plain := buildGuidetest(t)
	replay, ok := runGuidetest(t, plain, dir, "TestLock")
	seed := regexp.MustCompile(`=== RUN   TestLock/seed/` + regexp.QuoteMeta(filepath.Base(saved[1])) + `\n.*: lock open\n[\s\S]*--- FAIL: TestLock/seed/`)
	if ok || strings.Contains(replay, "guided") || !seed.MatchString(replay) {
		t.Fatalf("plain child did not fail replaying %s unguided with the guided run's message; output:\n%s", saved[1], replay)
	}

	out, ok = runGuidetest(t, guided, t.TempDir(), "TestParallel")
	if !ok {
		t.Fatalf("parallel child failed:\n%s", out)
	}
	if n, m := strings.Count(out, ", guided (sancov "), strings.Count(out, "another Run in this process is using the edge counters"); n != 1 || m != 1 {
		t.Fatalf("%d guided Runs and %d that fell back, want 1 and 1; output:\n%s", n, m, out)
	}
}

// cmpOverlay writes the comparison overlay for this toolchain, or skips
// the test where the go command cannot use one.
func cmpOverlay(t *testing.T) string {
	t.Helper()
	// The go command on PATH builds the child, so its GOROOT, not this
	// binary's, is the one the overlay must name.
	out, err := exec.Command("go", "env", "GOROOT", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot, gomodcache, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	path, err := cmpoverlay.Write(t.TempDir(), goroot, gomodcache)
	if err != nil {
		t.Skipf("no comparison overlay: %v", err)
	}
	return path
}

// TestGuidedComparisons checks comparison guidance end to end: with the
// overlay, a guided Run sees the operands of sut.Magic's comparison and
// writes the 64-bit value it wants into the choice, which random inputs
// would need 2⁶⁴ tries to find.
func TestGuidedComparisons(t *testing.T) {
	overlay := cmpOverlay(t)
	bin := buildGuidetest(t, "-overlay="+overlay, "-gcflags="+guidetest+"/...=-d=libfuzzer")
	out, ok := runGuidetest(t, bin, t.TempDir(), "TestMagic")
	if ok || !strings.Contains(out, ", comparisons) (rerun: fuzztape test github.com/tmc/fuzztape/internal/guidetest -run '^TestMagic$' -fuzztape.seed=1)") || !strings.Contains(out, "back door open") {
		t.Fatalf("guided child with comparisons did not find the magic value in 500 cases; output:\n%s", out)
	}
}

// TestComparisonHookReentry checks the comparison recorder's guard. Under
// -gcflags=all=-d=libfuzzer the recorder is itself instrumented, so its
// own comparisons call the hook again; unguarded, that recursion
// overflows the stack in every test, guided or not.
func TestComparisonHookReentry(t *testing.T) {
	overlay := cmpOverlay(t)
	bin := buildGuidetest(t, "-overlay="+overlay, "-gcflags=all=-d=libfuzzer")
	out, _ := runGuidetest(t, bin, t.TempDir(), "TestLock")
	if strings.Contains(out, "stack overflow") || !strings.Contains(out, "fuzztape's own code is instrumented") {
		t.Fatalf("all=-d=libfuzzer with the overlay: want a run that reports self-instrumentation; output:\n%s", out)
	}
}
