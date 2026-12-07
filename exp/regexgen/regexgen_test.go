package regexgen

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tmc/fuzztape"
)

func TestMatching(t *testing.T) {
	patterns := []string{
		`[a-z]{3,}-[0-9]+`,
		`[a-z]+@[a-z]+\.(com|org|net)`,
		`(ab|cd)*x`,
		`^[0-9]{1,6}$`,
		`\Afoo\z`,
		`(?i)hello world`,
		`(?i)[a-c]+`,
		`(?i)İ`,
		`\p{Greek}+`,
		`(?s).*`,
		`[^a]+`,
		``,
		`a?b*c+`,
	}
	rng := rand.New(rand.NewSource(1))
	for _, p := range patterns {
		g := MustMatching(p)
		re := regexp.MustCompile(`^(?:` + p + `)$`)
		for range 500 {
			d := make([]byte, 64)
			rng.Read(d)
			s := g(fuzztape.New(d))
			if !utf8.ValidString(s) {
				t.Fatalf("MustMatching(%q) produced invalid UTF-8 %q", p, s)
			}
			if !re.MatchString(s) {
				t.Fatalf("MustMatching(%q) produced non-matching %q", p, s)
			}
		}
	}
}

func TestMatchingFold(t *testing.T) {
	// Folded literals and folded classes both start at the lowest code point.
	if got := MustMatching(`(?i)hello`)(fuzztape.New(nil)); got != "HELLO" {
		t.Errorf("`(?i)hello` zero tape = %q, want %q", got, "HELLO")
	}
	if got := MustMatching(`(?i)[a-c]`)(fuzztape.New(nil)); got != "A" {
		t.Errorf("`(?i)[a-c]` zero tape = %q, want %q", got, "A")
	}
	// (?i)İ must only produce "İ" (never "i", which does not match).
	g := MustMatching(`(?i)İ`)
	rng := rand.New(rand.NewSource(1))
	for range 500 {
		d := make([]byte, 16)
		rng.Read(d)
		if s := g(fuzztape.New(d)); s != "İ" {
			t.Fatalf("`(?i)İ` = %q, want %q", s, "İ")
		}
	}
}

func TestMatchingErrors(t *testing.T) {
	tests := []struct {
		pattern, want string
	}{
		{`[unclosed`, "missing closing ]"},
		{`\bword\b`, `unsupported empty-width assertion in \b`},
		{`\Bfoo`, `unsupported empty-width assertion in \B`},
		{`a^b`, "unsupported empty-width assertion"},
		{`a$|b`, "unsupported empty-width assertion"},
		{`(?m)a$\nb`, "unsupported empty-width assertion"},
		{`[^\x00-\x{10ffff}]`, "pattern matches nothing"},
	}
	for _, tt := range tests {
		g, err := Matching(tt.pattern)
		if g != nil || err == nil || !strings.HasPrefix(err.Error(), "regexgen: ") || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Matching(%q) = %v, %v; want nil and an error containing %q", tt.pattern, g != nil, err, tt.want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Errorf("MustMatching(`\\b`) did not panic")
		}
	}()
	MustMatching(`\b`)
}

// TestMatchingShrinks checks that a failing match shrinks to a shortest
// one. Shrinking runs only inside Machine.Run, which fails its test, so
// each case runs in a child process and reports the shrunk value.
func TestMatchingShrinks(t *testing.T) {
	tests := []struct {
		pattern string
		fails   func(string) bool
		want    string
	}{
		{`[a-z]{3,}-[0-9]+`, func(string) bool { return true }, "aaa-0"},
		{`(ab|cd)*x`, func(s string) bool { return strings.Contains(s, "cd") }, "cdx"},
		{`[0-9]{1,6}`, func(s string) bool { n, err := strconv.Atoi(s); return err == nil && n >= 1000 }, "1000"},
	}
	if i, err := strconv.Atoi(os.Getenv("REGEXGEN_SHRINK")); err == nil {
		tt := tests[i]
		g := MustMatching(tt.pattern)
		m := fuzztape.Machine[struct{}]{
			Name:   "shrink",
			Init:   func(*fuzztape.T) struct{} { return struct{}{} },
			MaxOps: 1,
			Ops: []fuzztape.Op[struct{}]{{Name: "draw", Apply: func(t *fuzztape.T, _ struct{}) {
				if s := g(t.Tape); tt.fails(s) {
					t.Fatalf("matched %q", s)
				}
			}}},
			OnFailure: func(t *testing.T, data []byte, r fuzztape.Result) {
				fmt.Printf("SHRUNK %s\n", r.Failure.Message)
			},
		}
		t.Chdir(t.TempDir())
		m.Run(t, 2000)
		return
	}
	for i, tt := range tests {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMatchingShrinks$", "-fuzztape.seed=1")
		cmd.Env = append(os.Environ(), "REGEXGEN_SHRINK="+strconv.Itoa(i))
		out, _ := cmd.CombinedOutput()
		if want := fmt.Sprintf("SHRUNK matched %q\n", tt.want); !strings.Contains(string(out), want) {
			t.Errorf("%s shrank to something other than %q; output:\n%s", tt.pattern, tt.want, out)
		}
	}
}
