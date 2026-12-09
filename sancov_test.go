package fuzztape

import (
	"fmt"
	"go/build"
	"go/build/constraint"
	"os"
	"strings"
	"testing"

	"github.com/tmc/fuzztape/internal/guidance"
)

// TestSancovCeiling checks the Go version ceiling on sancov.go. It fails
// on a toolchain past the ceiling, which is how a maintainer running CI
// on a new Go release learns to check that release's linker and raise
// the ceiling. Users of the package never run it.
//
// cmphook.go's linknames must carry the same ceiling. The test also
// checks that sancov_other.go builds exactly when sancov.go does not,
// for every Go release, compiler and libfuzzer tag, so no build has
// both definitions or neither.
func TestSancovCeiling(t *testing.T) {
	on := buildConstraint(t, "sancov.go")
	off := buildConstraint(t, "sancov_other.go")
	if hook := buildConstraint(t, "cmphook.go"); hook.String() != on.String() {
		t.Errorf("cmphook.go builds for %s, want the ceiling of sancov.go, %s", hook, on)
	}

	tags := map[string]bool{build.Default.Compiler: true}
	for _, tag := range build.Default.ReleaseTags {
		tags[tag] = true
	}
	newest := build.Default.ReleaseTags[len(build.Default.ReleaseTags)-1]
	if !on.Eval(func(tag string) bool { return tags[tag] }) {
		t.Errorf("sancov.go does not build on %s: fuzztape reads no edge counters past its version ceiling.\n"+
			"Check that this release's linker still defines runtime.__start___sancov_cntrs and allows the reference, then raise the ceiling in sancov.go and sancov_other.go", newest)
	}

	for minor := 20; minor <= 40; minor++ {
		for _, compiler := range []string{"gc", "gccgo"} {
			for _, libfuzzer := range []bool{false, true} {
				set := func(tag string) bool {
					switch {
					case tag == compiler, tag == "libfuzzer" && libfuzzer:
						return true
					case strings.HasPrefix(tag, "go1."):
						var n int
						for _, c := range tag[len("go1."):] {
							n = n*10 + int(c-'0')
						}
						return n <= minor
					}
					return false
				}
				if on.Eval(set) == off.Eval(set) {
					t.Errorf("go1.%d %s libfuzzer=%v: sancov.go builds %v and sancov_other.go builds %v; want exactly one", minor, compiler, libfuzzer, on.Eval(set), off.Eval(set))
				}
				if v := fmt.Sprintf("go1.%d.0", minor); compiler == "gc" && !libfuzzer && guidance.Supported(v) != on.Eval(set) {
					t.Errorf("guidance.Supported(%q) = %v, but sancov.go builds %v there", v, guidance.Supported(v), on.Eval(set))
				}
			}
		}
	}
}

func buildConstraint(t *testing.T, file string) constraint.Expr {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(src)) {
		if constraint.IsGoBuild(line) {
			x, err := constraint.Parse(line)
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			return x
		}
	}
	t.Fatalf("%s: no //go:build line", file)
	return nil
}
