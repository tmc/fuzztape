package repro_test

import (
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/repro"
)

type counter struct{ n int }

var machine = fuzztape.Machine[*counter]{
	Init: func(t *fuzztape.T) *counter { return new(counter) },
	Ops: []fuzztape.Op[*counter]{
		{Name: "inc", Apply: func(t *fuzztape.T, c *counter) { c.n++ }},
		{Name: "dec", When: func(c *counter) bool { return c.n > 0 },
			Apply: func(t *fuzztape.T, c *counter) { c.n-- }},
	},
}

func TestReproParses(t *testing.T) {
	data := []byte{0x00, 0x01, 0xff, '"', '\\', '\n'}
	ops := opNames(machine.Exec(data))
	if len(ops) == 0 {
		t.Fatal("machine decoded no ops; the test would prove nothing")
	}
	src := mustFile(t, repro.Test{Package: "mypkg", Name: "TestQueueRepro", Machine: "machine", Data: data, Ops: ops})

	if _, err := parser.ParseFile(token.NewFileSet(), "repro_test.go", src, parser.AllErrors); err != nil {
		t.Fatalf("generated source does not parse: %v\n%s", err, src)
	}
	for _, want := range []string{"package mypkg", "func TestQueueRepro(t *testing.T)", "machine.Replay(t, data)"} {
		if !strings.Contains(src, want) {
			t.Errorf("generated source missing %q:\n%s", want, src)
		}
	}
	// The op sequence is what makes the file legible without running it.
	for _, op := range ops {
		if !strings.Contains(src, "//\t"+op) {
			t.Errorf("generated source does not record op %q:\n%s", op, src)
		}
	}
}

// TestReproEscapesData covers the bytes that would break a naive
// generator: quotes, backslashes, newlines, and non-UTF-8.
func TestReproEscapesData(t *testing.T) {
	data := []byte{0x00, '"', '\\', '\n', 0xff, 0xfe, '`'}
	src := mustFile(t, repro.Test{Package: "p", Name: "TestX", Machine: "m", Data: data})
	if _, err := parser.ParseFile(token.NewFileSet(), "x_test.go", src, parser.AllErrors); err != nil {
		t.Fatalf("generated source does not parse: %v\n%s", err, src)
	}
}

func TestReproNoOps(t *testing.T) {
	src, err := repro.Source(repro.Test{Name: "TestX", Machine: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(src, "no ops") {
		t.Errorf("empty trace not described:\n%s", src)
	}
}

// TestGeneratedFileCompilesAndRuns is the claim the package doc makes,
// checked rather than asserted: the generated file is built and run by
// a real toolchain, against this module, with no network access.
func TestGeneratedFileCompilesAndRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module in a temporary directory")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool in PATH")
	}
	root, err := moduleRoot()
	if err != nil {
		t.Skip(err.Error())
	}

	data := []byte{0x00, 0x01, 0x02, 0x00}
	ops := opNames(machine.Exec(data))
	dir := t.TempDir()

	// The generated test needs a machine to replay against, so the
	// throwaway module carries the same one this test uses.
	write(t, filepath.Join(dir, "go.mod"), `module repro

go 1.26

require github.com/tmc/fuzztape v0.0.0

replace github.com/tmc/fuzztape => `+root+"\n")
	write(t, filepath.Join(dir, "machine.go"), `package repro

import "github.com/tmc/fuzztape"

type counter struct{ n int }

var machine = fuzztape.Machine[*counter]{
	Init: func(t *fuzztape.T) *counter { return new(counter) },
	Ops: []fuzztape.Op[*counter]{
		{Name: "inc", Apply: func(t *fuzztape.T, c *counter) { c.n++ }},
	},
}
`)
	write(t, filepath.Join(dir, "repro_test.go"), mustFile(t, repro.Test{Package: "repro", Name: "TestRepro", Machine: "machine", Data: data, Ops: ops}))

	cmd := exec.Command(goTool, "test", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated test did not build and pass: %v\n%s", err, out)
	}
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Dir(dir), nil // the repro package sits one level down
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestReproMultilineOp covers an op whose text spans lines, as a panic
// value or a rejection reason can. Every line must stay inside the
// comment, or the generated file does not compile.
func TestReproMultilineOp(t *testing.T) {
	ops := []string{"inc", "dec (panicked: first\nsecond\r\nthird)", "inc (rejected: \r)"}
	src := mustFile(t, repro.Test{Package: "p", Name: "TestX", Machine: "m", Data: []byte{1}, Ops: ops})
	if _, err := parser.ParseFile(token.NewFileSet(), "x_test.go", src, parser.AllErrors); err != nil {
		t.Fatalf("generated source does not parse: %v\n%s", err, src)
	}
	for _, want := range []string{"//\tdec (panicked: first\n", "//\t\tsecond\n", "//\t\tthird)\n"} {
		if !strings.Contains(src, want) {
			t.Errorf("generated source missing %q:\n%s", want, src)
		}
	}
}

func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good_test.go")
	if err := repro.WriteFile(good, repro.Test{Package: "p", Name: "TestGood", Machine: "m", Data: []byte{1}, Ops: []string{"inc"}}); err != nil {
		t.Fatalf("WriteFile valid: %v", err)
	}
	b, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), good, b, parser.AllErrors); err != nil {
		t.Fatalf("written file does not parse: %v\n%s", err, b)
	}

	bad := filepath.Join(dir, "bad_test.go")
	if err := repro.WriteFile(bad, repro.Test{Package: "p", Name: "not a valid func", Machine: "m", Data: []byte{1}}); err == nil {
		t.Fatal("WriteFile accepted invalid Go identifier")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Errorf("WriteFile created %s on format error (stat err: %v)", bad, err)
	}
}

func mustFile(t *testing.T, test repro.Test) string {
	t.Helper()
	src, err := repro.File(test)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// TestInvalidGo checks that arguments that do not make valid Go are an
// error rather than unformatted source.
func TestInvalidGo(t *testing.T) {
	if src, err := repro.Source(repro.Test{Name: "TestX", Machine: "m("}); err == nil {
		t.Errorf("Source with Machine \"m(\" = %q, nil; want an error", src)
	}
	if src, err := repro.File(repro.Test{Package: "p", Name: "Test X", Machine: "m"}); err == nil {
		t.Errorf("File with Name \"Test X\" = %q, nil; want an error", src)
	}
	if err := repro.WriteFile(filepath.Join(t.TempDir(), "x_test.go"), repro.Test{Package: "p", Name: "TestX", Machine: "m("}); err == nil {
		t.Error("WriteFile with Machine \"m(\" = nil, want an error")
	}
}

// opNames returns the names of the ops res selected.
func opNames(res fuzztape.Result) []string {
	names := make([]string, len(res.Records))
	for i, r := range res.Records {
		names[i] = r.Name
	}
	return names
}
