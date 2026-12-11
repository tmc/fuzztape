package steer

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/tmc/fuzztape"
)

func guideChild(t *testing.T, run, scenario string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^" + run + "$", "-test.v"}, args...)...)
	cmd.Env = append(os.Environ(), "FUZZTAPE_CANARY=1", "FUZZTAPE_GUIDE="+scenario)
	b, err := cmd.CombinedOutput()
	return string(b), err == nil
}

// TestProposeSeesNew checks that Propose is told which inputs were
// kept: those reporting a feature no earlier input did.
func TestProposeSeesNew(t *testing.T) {
	news, all := 0, 0
	m := fuzztape.Machine[int]{
		Init:   func(*fuzztape.T) int { return 0 },
		Ops:    []fuzztape.Op[int]{{Name: "f", Apply: func(t *fuzztape.T, _ int) { t.Feature("k", uint64(t.IntN(3))) }}},
		Health: fuzztape.Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1, AllowUnapplied: []string{"*"}},
	}
	// 50 cases, so that -short does not scale the run down.
	Run(t, m, 50, func(in Input) [][]byte {
		all++
		if in.New {
			news++
		}
		return nil
	})
	if news < 1 || news > 3 || all < 45 {
		t.Errorf("Propose saw %d new inputs of %d; want 1 to 3 (3 features) of about 50", news, all)
	}
}

// magic is the value magicMachine fails on: one random 64-bit draw
// matches it with probability 2⁻⁶⁴.
const magic = 0x5a7e9c1b_0badf00d

func magicMachine() fuzztape.Machine[*int] {
	m := fuzztape.Machine[*int]{
		Name: "magic",
		Init: func(*fuzztape.T) *int { return new(int) },
		Ops: []fuzztape.Op[*int]{
			{Name: "word", Apply: func(t *fuzztape.T, s *int) {
				if v := t.Uint64(); v == magic {
					t.Fatalf("drew the magic word %#x", v)
				}
			}},
			{Name: "skip", Apply: func(t *fuzztape.T, s *int) { t.Bool() }},
		},
		Health: fuzztape.Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1, AllowUnapplied: []string{"*"}},
	}

	return m
}

// dictionary is a proposal function that patches each "uint64" read to each of
// words, the way a mined dictionary would.
func dictionary(words ...uint64) func(Input) [][]byte {
	return func(in Input) [][]byte {
		var out [][]byte
		for i, d := range in.Draws {
			if d.Kind != "uint64" {
				continue
			}
			for _, w := range words {
				if p, ok := in.Patch(i, w); ok {
					out = append(out, p)
				}
			}
		}
		return out
	}
}

var replayTokenRE = regexp.MustCompile(`-fuzztape\.replay=(ft1_[A-Za-z0-9_-]+)`)

// TestProposeReplayExact checks that a failure found through a proposed
// input replays the same with Propose set or not: the tape is saved,
// not the proposal.
func TestProposeReplayExact(t *testing.T) {
	if s := os.Getenv("FUZZTAPE_GUIDE"); strings.HasPrefix(s, "propose") {
		t.Chdir(t.TempDir())
		m := magicMachine()
		if s == "propose-off" {
			m.Run(t, 200)
		} else {
			f := dictionary(magic)
			Run(t, m, 200, func(in Input) [][]byte {
				if strings.HasPrefix(s, "propose-replay") {
					panic("proposal during replay")
				}
				return f(in)
			})
		}
		return
	}
	out, ok := guideChild(t, "TestProposeReplayExact", "propose-on", "-fuzztape.seed=3")
	if ok {
		t.Fatalf("child with Propose passed; want it to find the magic word:\n%s", out)
	}
	if !strings.Contains(out, "proposed inputs") {
		t.Errorf("census does not count proposed inputs:\n%s", out)
	}
	m := replayTokenRE.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no replay token in output:\n%s", out)
	}
	_, data, err := fuzztape.DecodeReplayToken(m[1])
	if err != nil {
		t.Fatal(err)
	}
	machine := magicMachine()
	if r := machine.Exec(data); r.Failure == nil || !strings.Contains(r.Failure.Message, "magic word") {
		t.Fatalf("saved input lost the failure: %x", data)
	}
	if got := machine.Shrink(data, nil); !bytes.Equal(got, data) {
		t.Fatalf("shrinking again without proposals changed %x to %x", data, got)
	}
	replay := map[string]string{}
	for _, scenario := range []string{"propose-replay", "propose-off"} {
		out, ok := guideChild(t, "TestProposeReplayExact", scenario, "-fuzztape.replay="+m[1])
		if ok {
			t.Fatalf("%s replay passed; want the magic word:\n%s", scenario, out)
		}
		i := strings.Index(out, "drew the magic word")
		if i < 0 {
			t.Fatalf("%s replay failed for another reason:\n%s", scenario, out)
		}
		replay[scenario] = scrubTimes(out[i:])
	}
	if replay["propose-replay"] != replay["propose-off"] {
		t.Errorf("replay differs with Propose on and off:\non:\n%s\noff:\n%s", replay["propose-replay"], replay["propose-off"])
	}
}

var (
	durationRE = regexp.MustCompile(`[0-9.]+(ns|µs|ms|s)\b`)
	addressRE  = regexp.MustCompile(`(?m)=> 0x[0-9a-f]+$`) // a *int state's %v
)

// scrubTimes replaces durations, and the addresses an op sequence
// prints as a pointer state, which differ from run to run.
func scrubTimes(s string) string {
	s = durationRE.ReplaceAllString(s, "fuzztape.T")
	return addressRE.ReplaceAllString(s, "=> ADDR")
}

// TestDrawsLabels checks the Label of each read of a machine's input:
// the op selector has none, and a generator's reads have its span's.
func TestDrawsLabels(t *testing.T) {
	var got Input
	m := fuzztape.Machine[int]{
		Init:   func(*fuzztape.T) int { return 0 },
		MaxOps: 1,
		Ops: []fuzztape.Op[int]{
			{Name: "a", Apply: func(t *fuzztape.T, _ int) { fuzztape.StringASCII(4)(t.Tape) }},
			{Name: "b", Apply: func(t *fuzztape.T, _ int) { t.Uint64() }},
		},
		Health: fuzztape.Health{MaxRejected: -1, MaxRejectedOps: -1, MaxOverrun: -1, AllowUnapplied: []string{"*"}},
	}
	Run(t, m, 50, func(in Input) [][]byte {
		if len(in.Draws) > len(got.Draws) {
			got = Input{Data: bytes.Clone(in.Data), Draws: in.Draws}
		}
		return nil
	})
	var labels []string
	for _, d := range got.Draws {
		labels = append(labels, d.Kind+":"+d.Label)
	}
	s := strings.Join(labels, " ")
	if !regexp.MustCompile(`^intN: intN:StringASCII( byte:char)+$`).MatchString(s) {
		t.Errorf("labels of the longest input = %q, want the selector unlabeled and StringASCII's reads labeled", s)
	}
}

// ExampleInput_Patch rewrites the one read of an input, a Tape.Uint64,
// to a value from a dictionary, as a proposal function would.
func ExampleInput_Patch() {
	data := make([]byte, 8)
	in := Input{
		Data:  data,
		Draws: []Draw{{Kind: "uint64", Off: 0, Len: 8}},
	}
	p, ok := in.Patch(0, 0x5a7e9c1b)
	fmt.Println(ok, binary.LittleEndian.Uint64(p) == 0x5a7e9c1b)
	fmt.Printf("%#x\n", fuzztape.New(p).Uint64())
	// Output:
	// true true
	// 0x5a7e9c1b
}

func ExampleInput_PatchBytes() {
	in := Input{Data: []byte{0}, Draws: []Draw{{Kind: "bytes", Bound: 8, Len: 1}}}
	p, ok := in.PatchBytes(0, []byte("Hi"))
	fmt.Println(string(fuzztape.New(p).Bytes(8)), ok)
	// Output: Hi true
}
func TestPatch(t *testing.T) {
	for _, tt := range []struct {
		kind     string
		data     []byte
		bound, v uint64
		ok       bool
	}{
		{"byte", []byte{0}, 0, 255, true}, {"bool", []byte{0}, 0, 2, false},
		{"uint64", []byte{1}, 0, 1, false}, {"intN", []byte{4, 1}, 5, 0, false},
		{"intN", make([]byte, 1), 5, 5, false}, {"bytes", []byte{1}, 8, 2, false},
		{"advance", []byte{1}, 0, 0, false},
	} {
		in := Input{Data: tt.data, Draws: []Draw{{Kind: tt.kind, Bound: tt.bound, Len: len(tt.data)}}}
		if _, ok := in.Patch(0, tt.v); ok != tt.ok {
			t.Errorf("%+v: ok = %t", tt, ok)
		}
	}
	for _, n := range []int{2, 4, 5, 1000} {
		data := []byte{200, 0, 0, 0, 0, 0, 0, 0, 0, 0xee}
		in := Input{Data: data, Draws: []Draw{{Kind: "intN", Bound: uint64(n), Len: 9}}}
		p, ok := in.Patch(0, uint64(n-1))
		tp := fuzztape.New(p)
		if !ok || tp.IntN(n) != n-1 || tp.Byte() != 0xee || data[0] != 200 {
			t.Errorf("IntN(%d) = %x, %v", n, p, ok)
		}
	}
}
