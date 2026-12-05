package fuzztape

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestArtifacts checks that a failing Run writes its input and draws
// report to the artifact directory under -test.artifacts, and writes
// nothing there without it.
func TestArtifacts(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		Machine[int]{
			MaxOps: 1,
			Init:   func(*T) int { return 0 },
			Ops: []Op[int]{{Name: "prop", Apply: func(t *T, _ int) {
				if b := t.Byte(); b > 200 {
					t.Fatalf("byte %d > 200", b)
				}
			}}},
		}.Run(t, 100)
		return
	}
	child := func(args ...string) string {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestArtifacts$", "-test.v"}, args...)...)
		cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1")
		b, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("child passed; output:\n%s", b)
		}
		return string(b)
	}

	if out := child(); strings.Contains(out, "wrote artifact") {
		t.Errorf("wrote artifacts without -test.artifacts; output:\n%s", out)
	}

	dir := t.TempDir()
	out := child("-test.artifacts", "-test.outputdir="+dir)
	var tapes, draws []string
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		switch {
		case strings.HasSuffix(path, ".tape.bin"):
			tapes = append(tapes, path)
		case strings.HasSuffix(path, ".draws.txt"):
			draws = append(draws, path)
		}
		return nil
	})
	if len(tapes) != 1 || len(draws) != 1 {
		t.Fatalf("artifact files: tapes %q, draws %q, want one of each; output:\n%s", tapes, draws, out)
	}
	if !strings.Contains(out, "wrote artifact "+tapes[0]) {
		t.Errorf("output does not name %s:\n%s", tapes[0], out)
	}
	if b, err := os.ReadFile(draws[0]); err != nil || !strings.Contains(string(b), "draws (") {
		t.Errorf("draws artifact = %q, %v; want a draws report", b, err)
	}
}
