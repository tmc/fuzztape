package fuzztape

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestEscapeName(t *testing.T) {
	for _, tt := range []struct {
		name, want string
	}{
		{"TestX", "TestX"},
		{"TestX/sub", "TestX%2Fsub"},
		{"TestPA/b_c", "TestPA%2Fb_c"},
		{"TestPA_b/c", "TestPA_b%2Fc"},
		{"TestX/a%2Fb", "TestX%2Fa%252Fb"},
		{"TestX/sub#01", "TestX%2Fsub%2301"},
		{`TestX/a:b*c?"<>|\`, "TestX%2Fa%3Ab%2Ac%3F%22%3C%3E%7C%5C"},
		{"TestX/\x01", "TestX%2F%01"},
	} {
		if got := escapeName(tt.name); got != tt.want {
			t.Errorf("escapeName(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestDefaultNameCountsRuns(t *testing.T) {
	for range 2 {
		t.Run("sub", func(t *testing.T) {
			var got []string
			for range 3 {
				got = append(got, defaultName(t))
			}
			want := []string{"TestDefaultNameCountsRuns%2Fsub", "TestDefaultNameCountsRuns%2Fsub#2", "TestDefaultNameCountsRuns%2Fsub#3"}
			if t.Name() != "TestDefaultNameCountsRuns/sub" {
				want = []string{"TestDefaultNameCountsRuns%2Fsub%2301", "TestDefaultNameCountsRuns%2Fsub%2301#2", "TestDefaultNameCountsRuns%2Fsub%2301#3"}
			}
			if strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("defaultName = %q, want %q", got, want)
			}
		})
	}
}

// TestDefaultCorpusCollisions checks that Runs with no Name never
// replay each other's saved inputs: neither two subtests whose names
// differ only in where a '/' falls, nor two Runs in one test.
func TestDefaultCorpusCollisions(t *testing.T) {
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		t.Chdir(t.TempDir())
		fail := Machine[*int]{
			Init:   func(*T) *int { return new(int) },
			MaxOps: 1,
			Ops:    []Op[*int]{{Name: "fail", Apply: func(t *T, _ *int) { t.Fatalf("boom") }}},
		}
		pass := Machine[*int]{
			Init:   func(*T) *int { return new(int) },
			MaxOps: 1,
			Ops:    []Op[*int]{{Name: "pass", Apply: func(*T, *int) {}}},
		}
		t.Run("a/b_c", func(t *testing.T) { fail.Run(t, 1) })
		t.Run("a_b/c", func(t *testing.T) { pass.Run(t, 1) })
		t.Run("twice", func(t *testing.T) {
			fail.Run(t, 1)
			pass.Run(t, 1)
		})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDefaultCorpusCollisions$", "-test.v")
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1")
	b, _ := cmd.CombinedOutput()
	out := string(b)
	wantAll(t, out,
		"saved failing input to testdata/fuzz/TestDefaultCorpusCollisions%2Fa%2Fb_c/",
		"saved failing input to testdata/fuzz/TestDefaultCorpusCollisions%2Ftwice/")
	for _, replay := range []string{"a_b/c/seed/", "twice/seed/"} {
		if strings.Contains(out, replay) {
			t.Errorf("a Run replayed another Run's saved input (%s); output:\n%s", replay, out)
		}
	}
}
