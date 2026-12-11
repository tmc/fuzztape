// Fuzztape runs every fuzz target in a module.
//
// Usage:
//
//	fuzztape list [-tags list] [dir]
//	fuzztape run [-tags list] [-time d] [-v] [dir]
//	fuzztape matrix [-tags list] [dir]
//	fuzztape test [go test flags] [packages]
//
// The go command fuzzes exactly one target, in one package, per
// invocation: -fuzz takes a regular expression matched against the
// targets of a single package, and go test refuses more than one
// package with it. So "fuzz everything for ten minutes" is not a
// command, it is a loop someone has to write, and "go test -fuzz ./..."
// does not report that error — it silently fuzzes one arbitrary target
// forever.
//
// This command is that loop. It finds the targets by parsing the test
// files, so it needs no build, and gives each its own budget.
//
// Discovery parses the test files rather than building them, so it
// works on a tree that does not compile — the state a repository is in
// precisely when someone wants to know what its fuzz targets are. It is
// one path, and it is loud about what that path cannot see.
//
// It matches func FuzzXxx(f *testing.F) against the name "testing" is
// bound to in that file, so a renamed import — func FuzzX(f *q.F) after
// import q "testing" — is found, and a *testing.F naming some other
// local package is reported rather than counted. It honors build
// constraints through go/build, so a file go test would not compile
// contributes no targets; -tags replaces any tags set in GOFLAGS, as it
// does for go test. A
// subdirectory with its own go.mod is a different module and is not
// walked.
//
// Anything it cannot decide is written to stderr and makes the command
// exit non-zero, because a fuzzer that quietly skips a target reports
// success for work it did not do.
//
// List prints the targets it found, one "package target" per line.
//
// Run fuzzes each target in turn for -time, which must be positive, and
// reports a table at the end. It exits non-zero if any target failed,
// and keeps going after a failure rather than stopping at the first:
// which targets a change broke is more useful than which one it broke
// first.
//
// Matrix prints the targets as JSON for a GitHub Actions matrix, each
// pkg a package pattern relative to dir, such as "./corpus", so a
// nightly workflow can fan the targets across runners and sidestep the
// one-target-per-invocation limit entirely:
//
//	strategy:
//	  fail-fast: false
//	  matrix:
//	    include: ${{ fromJSON(needs.discover.outputs.targets) }}
//
// Cache $GOCACHE/fuzz between runs, keyed per target. An uncached
// nightly fuzzer restarts from nothing every night.
//
// Test runs go test with its arguments, compiled for coverage-guided
// Machine.Run, with both kinds of guidance on: edge coverage and
// comparisons. It instruments the current module's packages (in a
// go.work workspace, every workspace module's), test packages included,
// with -gcflags=<module>/...=-d=libfuzzer, and no others: not the
// standard library, whose counters are noise, and not
// fuzztape, whose search must not chase its own coverage. Where the
// toolchain's internal/fuzz/trace.go is one it knows, it also writes an
// -overlay that sends the comparisons the build traces to fuzztape,
// which then rewrites the choices whose values a comparison saw; it
// says why when it cannot. It prints the go command before running it.
//
// Guidance needs Go 1.26 or 1.27. With any other toolchain, test says
// so and runs go test unguided. To run without comparison guidance, or
// without any, run go test directly, with or without the -gcflags.
package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tmc/fuzztape/internal/cmpoverlay"
	"github.com/tmc/fuzztape/internal/guidance"
)

func main() {
	log := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "fuzztape: "+format+"\n", args...)
	}
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	if cmd == "test" {
		os.Exit(guidedTest(args))
	}
	switch cmd {
	case "list", "matrix", "run":
	default:
		usage()
	}

	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	tags := fs.String("tags", "", "comma-separated build tags, replacing those in GOFLAGS")
	var fuzztime *time.Duration
	var verbose *bool
	if cmd == "run" {
		fuzztime = fs.Duration("time", 30*time.Second, "fuzzing budget per target")
		verbose = fs.Bool("v", false, "pass -v to go test")
	}
	fs.Parse(args)

	dir := "."
	switch rest := fs.Args(); len(rest) {
	case 0:
	case 1:
		dir = normalizeDir(rest[0])
	default:
		usage()
	}

	targets, gaps, err := discover(buildContext(*tags), dir)
	if err != nil {
		log("%v", err)
		os.Exit(1)
	}
	for _, g := range gaps {
		log("%s", g)
	}
	if len(targets) == 0 {
		log("no fuzz targets under %s", dir)
		os.Exit(1)
	}

	switch cmd {
	case "list":
		for _, t := range targets {
			fmt.Printf("%s %s\n", t.Pkg, t.Name)
		}
	case "matrix":
		b, err := matrixJSON(dir, targets)
		if err != nil {
			log("%v", err)
			os.Exit(1)
		}
		fmt.Println(string(b))
	case "run":
		if *fuzztime <= 0 {
			log("-time must be positive, got %v", *fuzztime)
			os.Exit(2)
		}
		if !run(dir, targets, *fuzztime, *verbose, *tags) {
			os.Exit(1)
		}
	}
	if len(gaps) > 0 {
		// The work that could be done was done and reported. Exiting
		// non-zero is what keeps a gap from reading as a clean run.
		log("%d target(s) could not be decided; see above", len(gaps))
		os.Exit(1)
	}
}

// matrixJSON encodes targets for a CI matrix, with each pkg rewritten
// by pkgPattern so it is a package pattern the go command accepts when
// run from dir.
func matrixJSON(dir string, targets []target) ([]byte, error) {
	out := make([]target, len(targets))
	for i, t := range targets {
		t.Pkg = pkgPattern(dir, t.Pkg)
		out[i] = t
	}
	return json.Marshal(out)
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
	fuzztape list [-tags list] [dir]
	fuzztape run [-tags list] [-time d] [-v] [dir]
	fuzztape matrix [-tags list] [dir]
	fuzztape test [go test flags] [packages]

fuzztape test builds with edge and comparison guidance on (Go 1.26
and 1.27); on other Go versions it says so and runs go test unguided.
`)
	os.Exit(2)
}

// A target is one fuzz target: the package directory holding it and the
// function name. The JSON field names are what a GitHub Actions matrix
// entry needs.
type target struct {
	Pkg  string `json:"pkg"`
	Name string `json:"name"`
}

// normalizeDir strips a trailing /... (or bare ...) package pattern
// suffix so filepath.WalkDir and cmd.Dir receive a real directory.
func normalizeDir(dir string) string {
	if dir == "..." {
		return "."
	}
	for _, sep := range []string{"/", string(filepath.Separator)} {
		if d, ok := strings.CutSuffix(dir, sep+"..."); ok {
			if d == "" {
				return sep // "/..." is the root
			}
			return d
		}
	}
	return dir
}

// discover walks dir and returns every fuzz target it finds, sorted.
//
// It reports the targets it is sure of, and separately the gaps: the
// places where a target may exist that it could not decide about. A gap
// is not an error — the walk continues and the other targets are still
// reported — but the caller is expected to print them and exit non-zero,
// because a target skipped in silence is indistinguishable from one that
// passed.
func discover(ctxt *build.Context, dir string) ([]target, []string, error) {
	var targets []target
	var gaps []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == "testdata" || name == "vendor" ||
				(path != dir && (name[0] == '.' || name[0] == '_')) {
				return filepath.SkipDir
			}
			// A directory with its own go.mod is a different module.
			// go test ./... stops at that boundary, so a target below
			// it would be listed and then never run.
			if path != dir {
				if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		// Build constraints decide whether go test compiles this file
		// at all. MatchFile answers from the name and the //go:build
		// line, with no build and no type-checking.
		switch ok, err := ctxt.MatchFile(filepath.Dir(path), filepath.Base(path)); {
		case err != nil:
			gaps = append(gaps, fmt.Sprintf("%s: build constraints: %v", path, err))
			return nil
		case !ok:
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			// A test file that does not parse has no discoverable
			// targets, but it is not a reason to abandon the walk.
			gaps = append(gaps, fmt.Sprintf("%s: %v", path, err))
			return nil
		}
		pkg := filepath.ToSlash(filepath.Dir(path))
		testing := testingName(f)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			switch name := fuzzParamPkg(fn); {
			case name == "":
			case testing != "" && name == testing:
				targets = append(targets, target{Pkg: pkg, Name: fn.Name.Name})
			case name == "testing":
				// *testing.F where testing is not the standard
				// library: a local package by that name, or a
				// dot-import. go test would not accept it as a
				// target, but saying so beats silence.
				gaps = append(gaps, fmt.Sprintf("%s: %s takes *testing.F but this file does not import \"testing\" under that name", path, fn.Name.Name))
			}
		}
		return nil
	})
	slices.SortFunc(targets, func(a, b target) int {
		if c := cmp.Compare(a.Pkg, b.Pkg); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	slices.Sort(gaps)
	return targets, gaps, err
}

// testingName returns the name the standard library's testing package is
// bound to in f, which is "testing" unless the import was renamed. It
// returns "" if f does not import testing, or imports it as _ or . —
// neither of which can spell *testing.F.
func testingName(f *ast.File) string {
	for _, spec := range f.Imports {
		if spec.Path.Value != `"testing"` {
			continue
		}
		if spec.Name == nil {
			return "testing"
		}
		if name := spec.Name.Name; name != "_" && name != "." {
			return name
		}
	}
	return ""
}

// isFuzzName reports whether name matches cmd/go's isTest(name, "Fuzz") rule:
// "Fuzz" itself, or "Fuzz" followed by a rune that is not a lowercase letter.
func isFuzzName(name string) bool {
	if !strings.HasPrefix(name, "Fuzz") {
		return false
	}
	if len(name) == len("Fuzz") {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len("Fuzz"):])
	return !unicode.IsLower(r)
}

// fuzzParamPkg reports the package qualifier of fn's sole parameter if fn
// has the shape go test recognizes for a fuzz target — func FuzzXxx(f
// *pkg.F), with no receiver, no type parameters, and no results — and ""
// if it does not. The caller decides whether that qualifier names the
// testing package.
func fuzzParamPkg(fn *ast.FuncDecl) string {
	if fn.Recv != nil || fn.Name == nil || !isFuzzName(fn.Name.Name) {
		return ""
	}
	if fn.Type.TypeParams != nil && fn.Type.TypeParams.NumFields() > 0 {
		return ""
	}
	if fn.Type.Results != nil || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return ""
	}
	field := fn.Type.Params.List[0]
	if len(field.Names) > 1 {
		return ""
	}
	star, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return ""
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "F" {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name
}

// buildContext returns the context discovery evaluates build constraints
// in: the default one, plus the -tags flag if it is set and the tags in
// GOFLAGS otherwise. The go command applies command-line flags after
// GOFLAGS, so a -tags flag replaces the GOFLAGS value rather than adding
// to it; matching that makes fuzztape see the files go test compiles.
func buildContext(tags string) *build.Context {
	ctxt := build.Default
	if tags != "" {
		ctxt.BuildTags = splitTags(tags)
	} else {
		ctxt.BuildTags = goflagsTags()
	}
	return &ctxt
}

// goflagsTags returns the tags set by -tags in GOFLAGS. GOFLAGS is a
// space-separated flag list, so the tags are the value of the last -tags
// in it, matching how the go command resolves a repeated flag.
func goflagsTags() []string {
	var tags []string
	fields := strings.Fields(os.Getenv("GOFLAGS"))
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if v, ok := strings.CutPrefix(f, "-tags="); ok {
			tags = splitTags(v)
		} else if v, ok := strings.CutPrefix(f, "--tags="); ok {
			tags = splitTags(v)
		} else if (f == "-tags" || f == "--tags") && i+1 < len(fields) {
			i++
			tags = splitTags(fields[i])
		}
	}
	return tags
}

// splitTags splits a -tags value, which is comma-separated.
func splitTags(v string) []string {
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// pkgPattern turns a target package directory into the relative package
// pattern the go command expects when run from base.
func pkgPattern(base, pkg string) string {
	if base != "" {
		if rel, err := filepath.Rel(base, pkg); err == nil {
			pkg = rel
		}
	}
	pkg = filepath.ToSlash(pkg)
	if pkg == "." || pkg == ".." || strings.HasPrefix(pkg, "./") || strings.HasPrefix(pkg, "../") || filepath.IsAbs(pkg) {
		return pkg
	}
	return "./" + pkg
}

// goTestArgs constructs the arguments to "go" for fuzzing target t from dir.
func goTestArgs(dir string, t target, fuzztime time.Duration, verbose bool, tags string) []string {
	args := []string{"test"}
	if verbose {
		args = append(args, "-v")
	}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	args = append(args,
		"-run", "^$", // no ordinary tests, only the fuzz target
		"-fuzz", "^"+t.Name+"$",
		"-fuzztime", fuzztime.String(),
		pkgPattern(dir, t.Pkg),
	)
	return args
}

// run fuzzes every target in turn and reports whether all passed.
func run(dir string, targets []target, fuzztime time.Duration, verbose bool, tags string) bool {
	type result struct {
		target
		err error
		dur time.Duration
	}
	results := make([]result, 0, len(targets))
	for i, t := range targets {
		fmt.Fprintf(os.Stderr, "fuzztape: [%d/%d] %s %s for %v\n", i+1, len(targets), t.Pkg, t.Name, fuzztime)
		start := time.Now()
		cmd := exec.Command("go", goTestArgs(dir, t, fuzztime, verbose, tags)...)
		if dir != "" {
			cmd.Dir = dir
		}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		results = append(results, result{t, cmd.Run(), time.Since(start).Round(time.Millisecond)})
	}

	ok := true
	fmt.Fprintln(os.Stderr, "\nfuzztape: summary")
	for _, r := range results {
		status := "ok"
		if r.err != nil {
			status, ok = "FAIL", false
		}
		fmt.Fprintf(os.Stderr, "\t%-6s %s %s (%v)\n", status, r.Pkg, r.Name, r.dur)
	}
	return ok
}

// fuzztapeModule is this module's path.
const fuzztapeModule = "github.com/tmc/fuzztape"

// enginePackages are the packages fuzztape's search is built from, which
// are never instrumented for guidance. They matter only in fuzztape's
// own module: another module's pattern does not match them.
var enginePackages = []string{
	fuzztapeModule,
	fuzztapeModule + "/internal/fuzzfile",
	fuzztapeModule + "/internal/guidance",
	fuzztapeModule + "/internal/steering",
	fuzztapeModule + "/internal/tapecodec",
}

// guidedTest runs go test with args, built for coverage guidance, and
// returns its exit code.
func guidedTest(args []string) int {
	out, err := exec.Command("go", "list", "-m").Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fuzztape: go list -m: %v\n", err)
		return 1
	}
	// In a go.work workspace go list -m prints every workspace module,
	// one per line, and each is instrumented.
	modules := strings.Fields(string(out))
	out, err = exec.Command("go", "env", "GOROOT", "GOMODCACHE", "GOVERSION").Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fuzztape: go env: %v\n", err)
		return 1
	}
	env := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(env) != 3 {
		fmt.Fprintf(os.Stderr, "fuzztape: go env: unexpected output %q\n", out)
		return 1
	}
	goroot, gomodcache, goversion := env[0], env[1], env[2]

	goArgs := append([]string{"test"}, args...)
	if !guidance.Supported(goversion) {
		fmt.Fprintf(os.Stderr, "fuzztape: no guidance: this fuzztape reads edge counters only on %s, not %s; running go test unguided\n", guidance.Versions, goversion)
	} else {
		dir, err := os.MkdirTemp("", "fuzztape-overlay")
		if err != nil {
			fmt.Fprintf(os.Stderr, "fuzztape: %v\n", err)
			return 1
		}
		defer os.RemoveAll(dir)
		overlay, err := cmpoverlay.Write(dir, goroot, gomodcache)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fuzztape: no comparison guidance: %v\n", err)
		}
		goArgs = guidedTestArgs(modules, overlay, args)
	}
	fmt.Fprintf(os.Stderr, "fuzztape: go %s\n", strings.Join(goArgs, " "))
	cmd := exec.Command("go", goArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return e.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "fuzztape: %v\n", err)
		return 1
	}
	return 0
}

// guidedTestArgs returns the go command arguments that run go test with
// args, instrumenting the packages of modules and, if overlay is not
// empty, routing comparisons through it. When fuzztape's own module is
// among them, the engine packages stay uninstrumented: a later -gcflags
// wins for the packages it matches.
func guidedTestArgs(modules []string, overlay string, args []string) []string {
	a := []string{"test"}
	for _, m := range modules {
		a = append(a, "-gcflags="+m+"/...=-d=libfuzzer")
	}
	if slices.Contains(modules, fuzztapeModule) {
		for _, p := range enginePackages {
			a = append(a, "-gcflags="+p+"=")
		}
	}
	if overlay != "" {
		a = append(a, "-overlay="+overlay)
	}
	return append(a, args...)
}
