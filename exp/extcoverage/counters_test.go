package extcoverage_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/tmc/fuzztape/exp/extcoverage"
)

// countersTest reads the Go counters a generated table's Mark leaves,
// in a package built with the fuzzing engine's instrumentation. It is
// the check that each foreign counter becomes one Go counter holding
// the count's bucket: that the compiler neither drops an empty case
// nor folds Mark's repeated calls into one.
//
// Counter k's own Go counter is the one Mark of a one-hot input raises
// for k alone; the counters every k raises belong to Mark's dispatch
// and to this test.
const countersTest = `package snap

import (
	"testing"
	"unsafe"
)

//go:linkname counters internal/fuzz._counters
var counters byte

//go:linkname ecounters internal/fuzz._ecounters
var ecounters byte

// coverage is the engine's view of the Go counters, as
// internal/fuzz reads it.
func coverage() []byte {
	return unsafe.Slice(&counters, uintptr(unsafe.Pointer(&ecounters))-uintptr(unsafe.Pointer(&counters)))
}

func TestCounters(t *testing.T) {
	cov := coverage()
	if len(cov) == 0 {
		t.Fatal("no Go counters: the package was built without -d=libfuzzer")
	}
	n := snapCoverage.Layout().Counters
	for _, tt := range []struct{ count, want byte }{
		{1, 1}, {2, 2}, {3, 2}, {4, 4}, {127, 64}, {128, 128}, {255, 128},
	} {
		after := make([][]byte, n)
		for k := range n {
			in := make([]byte, n)
			in[k] = tt.count
			clear(cov)
			if err := snapCoverage.Mark(snapCoverage.Layout(), in); err != nil {
				t.Fatal(err)
			}
			after[k] = append([]byte(nil), cov...)
		}
		for k := range n {
			var own []int
			for i := range cov {
				if after[k][i] == 0 {
					continue
				}
				alone := true
				for j := range n {
					if j != k && after[j][i] != 0 {
						alone = false
					}
				}
				if alone {
					own = append(own, i)
				}
			}
			if len(own) != 1 {
				t.Errorf("count %d: counter %d raised Go counters %v of its own, want one", tt.count, k, own)
				continue
			}
			if got := after[k][own[0]]; got != tt.want {
				t.Errorf("count %d: counter %d's Go counter holds %d, want %d", tt.count, k, got, tt.want)
			}
		}
	}
}
`

func TestMarkCounterValues(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module with fuzzing instrumentation")
	}
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/snap\n\ngo 1.26\n\nrequire github.com/tmc/fuzztape v0.0.0\n\nreplace github.com/tmc/fuzztape => "+root+"\n")
	write("snap_test.go", countersTest)
	var buf bytes.Buffer
	if err := extcoverage.Generate(&buf, "snap", "snapCoverage", extcoverage.Layout{Counters: 4, Digest: "test"}, &extcoverage.GenerateOptions{Command: []string{"test"}}); err != nil {
		t.Fatal(err)
	}
	write("zcoverage_test.go", buf.String())
	// -d=libfuzzer is what go test -fuzz compiles the main module with.
	cmd := exec.Command(gocmd, "test", "-count=1", "-gcflags=example.com/snap=-d=libfuzzer", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
}
