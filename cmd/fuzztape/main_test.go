package main

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/fuzztape/internal/guidance"
)

// TestDiscover covers what counts as a fuzz target and what does not.
// The near-misses matter more than the hits: a helper named Fuzzy or a
// target taking the wrong parameter must not be run as a target, because
// the go command would reject it and the whole sweep would report a
// failure that is not one.
func TestDiscover(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a_test.go"), `package a

import "testing"

func Fuzz(f *testing.F)        {}
func FuzzOne(f *testing.F)     {}
func FuzzTwo(f *testing.F)     {}
func Fuzz_under(f *testing.F)  {}
func Fuzz1(f *testing.F)       {}
func TestNotAFuzz(t *testing.T) {}
func FuzzWrongParam(t *testing.T) {}
func FuzzNoParams()            {}
func FuzzWithResult(f *testing.F) error { return nil }
func Fuzzy(f *testing.F)       {}
func FuzzGeneric[T any](f *testing.F) {}
func FuzzMultiParam(a, b *testing.F)  {}
`)
	// A non-test file is not scanned, however Fuzz-shaped its contents.
	write(t, filepath.Join(dir, "helpers.go"), `package a

import "testing"

func FuzzInNonTestFile(f *testing.F) {}
`)
	sub := filepath.Join(dir, "sub")
	mkdir(t, sub)
	write(t, filepath.Join(sub, "b_test.go"), `package b

import "testing"

func FuzzNested(f *testing.F) {}
`)
	// A target inside testdata belongs to a fixture, not to this module.
	td := filepath.Join(dir, "testdata")
	mkdir(t, td)
	write(t, filepath.Join(td, "c_test.go"), `package c

import "testing"

func FuzzInTestdata(f *testing.F) {}
`)
	// An unparsable test file must be reported and stepped over, not
	// abandon the walk: the targets in the rest of the tree still exist.
	write(t, filepath.Join(dir, "broken_test.go"), "package a\n\nfunc oops( {\n")

	targets, gaps, err := discover(buildContext(""), dir)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(gaps) != 1 || !strings.Contains(gaps[0], "broken_test.go") {
		t.Errorf("gaps = %v, want the unparsable file", gaps)
	}
	var names []string
	for _, tg := range targets {
		names = append(names, tg.Name)
	}
	want := []string{"Fuzz", "FuzzOne", "FuzzTwo", "Fuzz_under", "Fuzz1", "FuzzNested"}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("discovered %v, want %v", names, want)
	}
}

// TestDiscoverSorted pins the order, because a matrix that reshuffles
// between runs makes its per-target caches useless.
func TestDiscoverSorted(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"z", "a", "m"} {
		sub := filepath.Join(dir, name)
		mkdir(t, sub)
		write(t, filepath.Join(sub, name+"_test.go"), "package "+name+`

import "testing"

func FuzzB(f *testing.F) {}
func FuzzA(f *testing.F) {}
`)
	}
	targets, _, err := discover(buildContext(""), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(targets, func(x, y target) int {
		if c := cmp.Compare(x.Pkg, y.Pkg); c != 0 {
			return c
		}
		return cmp.Compare(x.Name, y.Name)
	}) {
		t.Errorf("targets not sorted: %v", targets)
	}
}

func TestPkgPattern(t *testing.T) {
	abs := filepath.Join(string(filepath.Separator), "abs", "mod")
	for _, tc := range []struct{ base, pkg, want string }{
		{".", ".", "."},
		{".", "sub", "./sub"},
		{".", "./sub", "./sub"},
		{".", "a/b", "./a/b"},
		{"sub", "sub", "."},
		{"sub", "sub/nested", "./nested"},
		{abs, abs, "."},
		{abs, filepath.Join(abs, "sub"), "./sub"},
		{abs, filepath.Join(abs, "a", "b"), "./a/b"},
	} {
		if got := pkgPattern(tc.base, tc.pkg); got != tc.want {
			t.Errorf("pkgPattern(%q, %q) = %q, want %q", tc.base, tc.pkg, got, tc.want)
		}
	}
}

func TestGoTestArgs(t *testing.T) {
	abs := filepath.Join(string(filepath.Separator), "abs", "mod")
	for _, tc := range []struct {
		name     string
		dir      string
		target   target
		fuzztime time.Duration
		verbose  bool
		tags     string
		want     []string
	}{
		{
			name:     "default",
			dir:      ".",
			target:   target{Pkg: "sub", Name: "FuzzOne"},
			fuzztime: 30 * time.Second,
			want:     []string{"test", "-run", "^$", "-fuzz", "^FuzzOne$", "-fuzztime", "30s", "./sub"},
		},
		{
			name:     "verbose_and_tags",
			dir:      ".",
			target:   target{Pkg: ".", Name: "FuzzOne"},
			fuzztime: 5 * time.Second,
			verbose:  true,
			tags:     "extra,slow",
			want:     []string{"test", "-v", "-tags", "extra,slow", "-run", "^$", "-fuzz", "^FuzzOne$", "-fuzztime", "5s", "."},
		},
		{
			name:     "abs_dir_with_tags",
			dir:      abs,
			target:   target{Pkg: filepath.Join(abs, "pkg"), Name: "FuzzAbs"},
			fuzztime: 10 * time.Second,
			tags:     "extra",
			want:     []string{"test", "-tags", "extra", "-run", "^$", "-fuzz", "^FuzzAbs$", "-fuzztime", "10s", "./pkg"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := goTestArgs(tc.dir, tc.target, tc.fuzztime, tc.verbose, tc.tags)
			if !slices.Equal(got, tc.want) {
				t.Errorf("goTestArgs() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDiscoverEmpty(t *testing.T) {
	targets, _, err := discover(buildContext(""), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 0 {
		t.Errorf("found %v in an empty tree", targets)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestDiscoverRenamedImport covers both directions of the qualifier
// question, which discovery answers from the file's own imports rather
// than by type-checking: a renamed testing import is a real target, and
// a *testing.F that does not come from the standard library is a gap
// rather than a silently counted target.
func TestDiscoverRenamedImport(t *testing.T) {
	dir := t.TempDir()
	mkdir(t, filepath.Join(dir, "renamed"))
	write(t, filepath.Join(dir, "renamed", "a_test.go"), `package a

import q "testing"

func FuzzRenamed(f *q.F) {}
`)
	mkdir(t, filepath.Join(dir, "impostor"))
	write(t, filepath.Join(dir, "impostor", "a_test.go"), `package a

import "example.com/testing"

func FuzzImpostor(f *testing.F) {}
`)
	targets, gaps, err := discover(buildContext(""), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Name != "FuzzRenamed" {
		t.Errorf("targets = %v, want just FuzzRenamed", targets)
	}
	if len(gaps) != 1 || !strings.Contains(gaps[0], "FuzzImpostor") {
		t.Errorf("gaps = %v, want FuzzImpostor reported", gaps)
	}
}

// TestDiscoverBuildTags checks that a file go test would not compile
// contributes no targets, and that -tags brings it back.
func TestDiscoverBuildTags(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a_test.go"), `//go:build extra

package a

import "testing"

func FuzzTagged(f *testing.F) {}
`)
	for _, tc := range []struct {
		tags    string
		goflags string
		want    int
	}{
		{"", "", 0},
		{"extra", "", 1},
		{"", "-tags=extra", 1}, // GOFLAGS alone is enough
		{"", "-tags extra", 1}, // space-separated -tags in GOFLAGS
		{"extra", "-tags=other", 1},
		{"other", "-tags=extra", 0}, // -tags replaces GOFLAGS, as in go test
	} {
		t.Setenv("GOFLAGS", tc.goflags)
		targets, gaps, err := discover(buildContext(tc.tags), dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(targets) != tc.want || len(gaps) != 0 {
			t.Errorf("tags=%q GOFLAGS=%q: targets %v, gaps %v, want %d targets and no gaps", tc.tags, tc.goflags, targets, gaps, tc.want)
		}
	}
}

// TestDiscoverNestedModule checks the module boundary. go test ./... does
// not descend into a nested module, so listing a target from one would
// promise work that run could never do.
func TestDiscoverNestedModule(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	mkdir(t, sub)
	write(t, filepath.Join(sub, "go.mod"), "module example.com/sub\n\ngo 1.25\n")
	write(t, filepath.Join(sub, "a_test.go"), `package a

import "testing"

func FuzzNested(f *testing.F) {}
`)
	targets, gaps, err := discover(buildContext(""), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 0 || len(gaps) != 0 {
		t.Errorf("targets %v, gaps %v, want nothing from a nested module", targets, gaps)
	}
}

func TestGoflagsTags(t *testing.T) {
	for _, tc := range []struct {
		goflags string
		want    []string
	}{
		{"", nil},
		{"-tags=a,b", []string{"a", "b"}},
		{"-tags a,b", []string{"a", "b"}},
		{"--tags a", []string{"a"}},
		{"-mod=mod -tags=a", []string{"a"}},
		{"-mod=mod -tags a", []string{"a"}},
		{"-tags=a -tags=b", []string{"b"}}, // last wins, as in the go command
		{"-tags=a -tags b", []string{"b"}},
		{"-tags a -tags=b", []string{"b"}},
		{"--tags=a", []string{"a"}},
		{"-tags=", nil},
		{"-tags", nil},
	} {
		t.Setenv("GOFLAGS", tc.goflags)
		if got := goflagsTags(); !slices.Equal(got, tc.want) {
			t.Errorf("GOFLAGS=%q: got %v, want %v", tc.goflags, got, tc.want)
		}
	}
}

func TestDiscoverDotDotDot(t *testing.T) {
	dir := t.TempDir()
	mkdir(t, filepath.Join(dir, "sub"))
	write(t, filepath.Join(dir, "sub", "a_test.go"), `package sub

import "testing"

func FuzzSub(f *testing.F) {}
`)
	t.Chdir(dir)
	for _, arg := range []string{"./...", "...", filepath.Join(dir, "..."), "sub/...", "sub/"} {
		t.Run(arg, func(t *testing.T) {
			targets, gaps, err := discover(buildContext(""), normalizeDir(arg))
			if err != nil {
				t.Fatalf("discover(%q): %v", arg, err)
			}
			if len(gaps) != 0 {
				t.Errorf("discover(%q) gaps = %v", arg, gaps)
			}
			if len(targets) != 1 || targets[0].Name != "FuzzSub" {
				t.Errorf("discover(%q) targets = %v, want [FuzzSub]", arg, targets)
			}
		})
	}
}

func TestNormalizeDir(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"...", "."},
		{"./...", "."},
		{"/...", "/"},
		{"a/...", "a"},
		{"a/b/...", "a/b"},
		{"a", "a"},
		{"a...", "a..."}, // a pattern prefix, not a directory walk
	} {
		if got := normalizeDir(tc.in); got != tc.want {
			t.Errorf("normalizeDir(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestDiscoverIgnoredDirs checks that directories go ignores are not
// walked: names beginning with "." or "_", including "_" itself.
func TestDiscoverIgnoredDirs(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"_", "_old", ".hidden"} {
		mkdir(t, filepath.Join(dir, name))
		write(t, filepath.Join(dir, name, "a_test.go"), `package a

import "testing"

func FuzzIgnored(f *testing.F) {}
`)
	}
	targets, gaps, err := discover(buildContext(""), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 0 || len(gaps) != 0 {
		t.Errorf("targets %v, gaps %v, want nothing from ignored directories", targets, gaps)
	}
}

// TestMatrixJSON checks that each matrix pkg is a package pattern the
// go command accepts when run from the directory given to matrix.
func TestMatrixJSON(t *testing.T) {
	for _, tt := range []struct {
		dir  string
		pkgs []string
		want string
	}{
		{"", []string{"corpus", "./b", "."}, `[{"pkg":"./corpus","name":"FuzzA"},{"pkg":"./b","name":"FuzzA"},{"pkg":".","name":"FuzzA"}]`},
		{"mod", []string{"mod/corpus", "mod"}, `[{"pkg":"./corpus","name":"FuzzA"},{"pkg":".","name":"FuzzA"}]`},
	} {
		var targets []target
		for _, p := range tt.pkgs {
			targets = append(targets, target{Pkg: p, Name: "FuzzA"})
		}
		got, err := matrixJSON(tt.dir, targets)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tt.want {
			t.Errorf("matrixJSON(%q, %q) = %s, want %s", tt.dir, tt.pkgs, got, tt.want)
		}
	}
}

// TestRunRejectsNonPositiveTime builds the command and checks that a
// zero budget fails before go test is started.
func TestRunRejectsNonPositiveTime(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the command")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fuzztape")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	write(t, filepath.Join(dir, "a_test.go"), "package a\n\nimport \"testing\"\n\nfunc FuzzOne(f *testing.F) {}\n")
	for _, d := range []string{"0s", "-1s"} {
		out, err := exec.Command(bin, "run", "-time="+d, dir).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "-time must be positive") {
			t.Errorf("-time=%s: err = %v, output %q", d, err, out)
		}
	}
}

func TestGuidedTestArgs(t *testing.T) {
	tests := []struct {
		modules []string
		overlay string
		args    []string
		want    []string
	}{
		{[]string{"example.com/m"}, "", []string{"-run", "TestX", "./..."},
			[]string{"test", "-gcflags=example.com/m/...=-d=libfuzzer", "-run", "TestX", "./..."}},
		{[]string{"example.com/m"}, "/tmp/o.json", []string{"."},
			[]string{"test", "-gcflags=example.com/m/...=-d=libfuzzer", "-overlay=/tmp/o.json", "."}},
		{[]string{fuzztapeModule}, "", []string{"./internal/guidetest"},
			[]string{"test", "-gcflags=github.com/tmc/fuzztape/...=-d=libfuzzer", "-gcflags=github.com/tmc/fuzztape=", "-gcflags=github.com/tmc/fuzztape/internal/fuzzfile=", "-gcflags=github.com/tmc/fuzztape/internal/guidance=", "-gcflags=github.com/tmc/fuzztape/internal/steering=", "-gcflags=github.com/tmc/fuzztape/internal/tapecodec=", "./internal/guidetest"}},
		{[]string{"example.com/a", "example.com/b"}, "", []string{"./..."},
			[]string{"test", "-gcflags=example.com/a/...=-d=libfuzzer", "-gcflags=example.com/b/...=-d=libfuzzer", "./..."}},
		{[]string{"example.com/a", fuzztapeModule}, "", []string{"./..."},
			[]string{"test", "-gcflags=example.com/a/...=-d=libfuzzer", "-gcflags=github.com/tmc/fuzztape/...=-d=libfuzzer", "-gcflags=github.com/tmc/fuzztape=", "-gcflags=github.com/tmc/fuzztape/internal/fuzzfile=", "-gcflags=github.com/tmc/fuzztape/internal/guidance=", "-gcflags=github.com/tmc/fuzztape/internal/steering=", "-gcflags=github.com/tmc/fuzztape/internal/tapecodec=", "./..."}},
	}
	for _, tt := range tests {
		if got := guidedTestArgs(tt.modules, tt.overlay, tt.args); !slices.Equal(got, tt.want) {
			t.Errorf("guidedTestArgs(%q, %q, %q) =\n\t%q\nwant\n\t%q", tt.modules, tt.overlay, tt.args, got, tt.want)
		}
	}
}

// TestEnginePackages checks that enginePackages lists every package of
// this module that fuzztape's root package is built from, so fuzztape
// test never instruments the search.
func TestEnginePackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", fuzztapeModule).Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if (p == fuzztapeModule || strings.HasPrefix(p, fuzztapeModule+"/")) && !slices.Contains(enginePackages, p) {
			t.Errorf("fuzztape depends on %s, which enginePackages does not list", p)
		}
	}
}

// TestGuidedTestPastCeiling checks that fuzztape test on a Go release
// fuzztape cannot guide says so and runs go test plainly, rather than
// building with instrumentation nothing will read. A stand-in go command
// reports go1.28 and records the arguments it is given.
func TestGuidedTestPastCeiling(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the command")
	}
	if runtime.GOOS == "windows" {
		t.Skip("stand-in go command is a shell script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fuzztape")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	fakebin := filepath.Join(dir, "bin")
	if err := os.Mkdir(fakebin, 0o777); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "args")
	write(t, filepath.Join(fakebin, "go"), `#!/bin/sh
case "$1" in
list) echo example.com/m ;;
env) printf '%s\n' "`+dir+`/goroot" "`+dir+`/gomodcache" "go1.28.0" ;;
test) echo "$@" > `+argsFile+` ;;
esac
`)
	if err := os.Chmod(filepath.Join(fakebin, "go"), 0o777); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "test", "-run", "TestX", ".")
	cmd.Env = append(os.Environ(), "PATH="+fakebin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fuzztape test: %v\n%s", err, out)
	}
	if want := "fuzztape: no guidance: this fuzztape reads edge counters only on go1.26 and go1.27, not go1.28.0; running go test unguided"; !strings.Contains(string(out), want) {
		t.Errorf("output does not say why guidance is off; want %q in:\n%s", want, out)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("go test was not run: %v", err)
	}
	if got := strings.TrimSpace(string(args)); got != "test -run TestX ." {
		t.Errorf("go %s; want go test -run TestX .", got)
	}
}

// TestGuidedTestWorkspace checks that fuzztape test in a go.work
// workspace instruments each of the workspace's modules, rather than
// building one -gcflags pattern out of every line go list -m prints.
// A stand-in go command passes everything to the real one except go
// test, whose arguments it records.
func TestGuidedTestWorkspace(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the command")
	}
	if runtime.GOOS == "windows" {
		t.Skip("stand-in go command is a shell script")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out, err := exec.Command(gobin, "env", "GOVERSION").Output()
	if err != nil {
		t.Fatalf("go env GOVERSION: %v", err)
	}
	if !guidance.Supported(strings.TrimSpace(string(out))) {
		t.Skipf("fuzztape test does not guide %s", out)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fuzztape")
	if out, err := exec.Command(gobin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	fakebin := filepath.Join(dir, "bin")
	mkdir(t, fakebin)
	argsFile := filepath.Join(dir, "args")
	write(t, filepath.Join(fakebin, "go"), `#!/bin/sh
if [ "$1" = test ]; then printf '%s\0' "$@" > `+argsFile+`; exit 0; fi
exec `+gobin+` "$@"
`)
	if err := os.Chmod(filepath.Join(fakebin, "go"), 0o777); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(dir, "ws")
	for _, m := range []string{"a", "b"} {
		mkdir(t, filepath.Join(ws, m))
		write(t, filepath.Join(ws, m, "go.mod"), "module example.com/"+m+"\n\ngo 1.26\n")
		write(t, filepath.Join(ws, m, m+".go"), "package "+m+"\n")
	}
	write(t, filepath.Join(ws, "go.work"), "go 1.26\n\nuse (\n\t./a\n\t./b\n)\n")

	cmd := exec.Command(bin, "test", "./a/...", "./b/...")
	cmd.Dir = ws
	cmd.Env = append(os.Environ(),
		"PATH="+fakebin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GOWORK="+filepath.Join(ws, "go.work"),
		"GOFLAGS=-mod=readonly")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fuzztape test: %v\n%s", err, out)
	}
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("go test was not run: %v", err)
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	for _, want := range []string{"-gcflags=example.com/a/...=-d=libfuzzer", "-gcflags=example.com/b/...=-d=libfuzzer"} {
		if !slices.Contains(args, want) {
			t.Errorf("go test args %q lack %q", args, want)
		}
	}
}
