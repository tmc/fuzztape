package fuzztape

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// flakyExecs counts the executions of a flaky machine, and flakySeen the
// values its put op has drawn. They are package state, as the hidden
// state that makes a real machine nondeterministic usually is.
var (
	flakyExecs int
	flakySeen  map[int]bool
	flakyCoin  *rand.Rand
)

// flaky returns a machine whose failure is not a function of its input,
// and resets the state it depends on. Each case puts values in 0..255.
//
//   - "first": every put fails at site A on the first execution, and
//     after it only put(0) fails, at site B. A replay of an input that
//     draws no 0 passes, while smaller inputs fail at another site.
//   - "seen": put(v) fails at site A when v >= 50, as a function of the
//     input, and when v < 50 only the first time v is drawn. The
//     shrinker sees put(0) fail once and keeps it; no replay of it fails.
//   - "alternate": every put fails at site A on odd executions only.
//   - "plateau": put(v) fails at site A when v >= 20, as a function of
//     the input, and when v < 20 on odd executions only. Shrinking
//     passes through steady inputs on its way to a flaky one.
//   - "switch": every put fails at site A on the first execution and at
//     site B on every later one, so a replay fails, but not as found.
//   - "coin": put(v) fails at site A when v >= 50, as a function of the
//     input, and when v < 50 on a coin flip from flakyCoin. The input
//     fails every time; a smaller one may fail half the time.
//   - "steady": put(v) fails at site A when v >= 50, as a function of
//     the input, and when v < 50 on odd executions only. The input fails
//     every time; a smaller one may fail only every other time.
func flaky(kind string, bubble bool) Machine[*int] {
	flakyExecs, flakySeen = 0, map[int]bool{}
	put := func(t *T, _ *int, v int) {
		switch kind {
		case "first":
			if flakyExecs == 1 {
				t.Fatalf("site A")
			}
			if v == 0 {
				t.Fatalf("site B")
			}
		case "seen":
			fail := v >= 50 || !flakySeen[v]
			flakySeen[v] = true
			if fail {
				t.Fatalf("site A: %d", v)
			}
		case "alternate":
			if flakyExecs%2 == 1 {
				t.Fatalf("site A")
			}
		case "coin":
			if v >= 50 || flakyCoin.Intn(2) == 0 {
				t.Fatalf("site A: %d", v)
			}
		case "steady":
			if v >= 50 || flakyExecs%2 == 1 {
				t.Fatalf("site A: %d", v)
			}
		case "plateau":
			if v >= 20 || flakyExecs%2 == 1 {
				t.Fatalf("site A: %d", v)
			}
		case "switch":
			if flakyExecs == 1 {
				t.Fatalf("site A")
			}
			t.Fatalf("site B")
		}
	}
	return Machine[*int]{
		Bubble: bubble,
		Init:   func(*T) *int { flakyExecs++; return new(int) },
		Ops:    []Op[*int]{NewRecordedOp("put", IntRange(0, 255), func(v int) string { return fmt.Sprint(v) }, put)},
	}
}

// flakyInput is a failing input of flaky: eight puts of 255.
var flakyInput = bytes.Repeat([]byte{0xff}, 16)

// TestShrinkConfirm checks that shrink never returns an input it did not
// see fail as the original did: a failure that does not reproduce is not
// shrunk toward another failure, a shrunk input that does not reproduce
// is not returned, and a failure that reproduces on some replays still
// shrinks.
//
// The tests pin the default shrinker. Under -fuzztape.shrink=bytes the
// "seen" case shrinks to put(1) put(128) instead, which fails as a
// function of its input and is a correct result, but one that does not
// exercise the final check.
func TestShrinkConfirm(t *testing.T) {
	useShrinker(t, true)
	for _, tt := range []struct {
		kind  string
		check func(t *testing.T, m Machine[*int], out []byte)
	}{
		{"first", wantUnshrunk},
		{"seen", wantFails},
		{"switch", wantUnshrunk},
		{"steady", wantSteady},
		{"plateau", wantSmallerSteady},
		{"alternate", func(t *testing.T, _ Machine[*int], out []byte) {
			if bytes.Equal(out, flakyInput) {
				t.Errorf("did not shrink %x", out)
			}
		}},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			m := flaky(tt.kind, false)
			want := m.exec1(flakyInput, nil, nil).Failure
			if want == nil || !strings.HasPrefix(want.Message, "site A") {
				t.Fatalf("first execution of %x failed with %v; want site A", flakyInput, want)
			}
			out, _ := m.shrink(t, flakyInput, want, nil)
			tt.check(t, m, out)
		})
	}
}

// TestShrinkConfirmCoin checks that shrinking an input that fails every
// time returns one that fails every time, when smaller inputs fail half
// the time at random. With four confirming replays a result that fails
// half the time was returned in about one shrink in 16; the mcptest
// spike saw its shrunk inputs turn flaky this way.
func TestShrinkConfirmCoin(t *testing.T) {
	useShrinker(t, true)
	// The count depends on measured times; pin it, so that a slow
	// replay on a loaded machine cannot lower it. confirmCount has its
	// own test.
	old := confirmCount
	defer func() { confirmCount = old }()
	confirmCount = func(time.Duration, time.Duration) int { return maxConfirmReplays }
	const trials = 200
	flakyResults := 0
	for seed := range int64(trials) {
		m := flaky("coin", false)
		flakyCoin = rand.New(rand.NewSource(seed))
		want := m.exec1(flakyInput, nil, nil).Failure
		out, _ := m.shrink(t, flakyInput, want, nil)
		for _, r := range m.exec1(out, nil, nil).Records {
			if v, _ := strconv.Atoi(r.Args); v < 50 {
				flakyResults++
				t.Logf("seed %d: shrunk %x to %x (%s), which fails half the time", seed, flakyInput, out, render(m.exec1(out, nil, nil)))
				break
			}
		}
	}
	if flakyResults > 0 {
		t.Errorf("%d of %d shrinks returned an input that fails half the time; want 0", flakyResults, trials)
	}
}

func TestConfirmCount(t *testing.T) {
	for _, tt := range []struct {
		search, cost time.Duration
		want         int
	}{
		{time.Millisecond, time.Microsecond, maxConfirmReplays},
		{0, 0, maxConfirmReplays},
		{time.Second, 50 * time.Millisecond, confirmReplays + 2},        // 100ms slack: 2 more
		{80 * time.Second, 100 * time.Millisecond, confirmReplays + 12}, // 10s: 100 more, capped
		{20 * time.Second, 500 * time.Millisecond, confirmReplays + 5},  // 2.5s: 5 more
		{time.Minute, 30 * time.Second, confirmReplays},                 // none fit
	} {
		if got := confirmCount(tt.search, tt.cost); got != tt.want {
			t.Errorf("confirmCount(%v, %v) = %d; want %d", tt.search, tt.cost, got, tt.want)
		}
	}
}

// wantUnshrunk checks that out is flakyInput.
func wantUnshrunk(t *testing.T, m Machine[*int], out []byte) {
	t.Helper()
	if !bytes.Equal(out, flakyInput) {
		res := m.exec1(out, nil, nil)
		t.Errorf("shrunk %x to %x (%s, now failing with %v); want it unshrunk", flakyInput, out, render(res), res.Failure)
	}
}

// wantFails checks that out fails at site A when replayed. The assertion
// is the message, not Failure.sameAs, which is what shrink itself uses.
func wantFails(t *testing.T, m Machine[*int], out []byte) {
	t.Helper()
	res := m.exec1(out, nil, nil)
	if res.Failure == nil || !strings.HasPrefix(res.Failure.Message, "site A") {
		t.Errorf("shrunk %x to %x (%s), which now fails with %v; want site A", flakyInput, out, render(res), res.Failure)
	}
}

// wantSteady checks that out fails at site A on each of confirmReplays
// replays, as flakyInput does under "steady".
func wantSteady(t *testing.T, m Machine[*int], out []byte) {
	t.Helper()
	for i := range confirmReplays {
		res := m.exec1(out, nil, nil)
		if res.Failure == nil || !strings.HasPrefix(res.Failure.Message, "site A") {
			t.Errorf("shrunk %x to %x (%s), which passed replay %d; want it to fail on every replay", flakyInput, out, render(res), i+1)
			return
		}
	}
}

// wantSmallerSteady checks that out is smaller than flakyInput and fails
// on every replay.
func wantSmallerSteady(t *testing.T, m Machine[*int], out []byte) {
	t.Helper()
	if len(out) >= len(flakyInput) {
		t.Errorf("shrunk %x to %x (%s); want a smaller input", flakyInput, out, render(m.exec1(out, nil, nil)))
	}
	wantSteady(t, m, out)
}

// TestShrinkConfirmReport checks, in a child process, what Run's report
// of a nondeterministic failure logs and saves, with and without Bubble:
// the original input, said not to be shrunk, and why, or under "seen" a
// smaller input kept on the way that fails on replay.
func TestShrinkConfirmReport(t *testing.T) {
	useShrinker(t, true) // see TestShrinkConfirm; the child inherits it
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		for _, bubble := range []bool{false, true} {
			for _, kind := range []string{"first", "seen", "switch"} {
				t.Run(fmt.Sprintf("bubble=%v/%s", bubble, kind), func(t *testing.T) {
					t.Chdir(t.TempDir())
					m := flaky(kind, bubble)
					m.Name = "FuzzFlaky"
					// The case that found the failure is the first
					// execution, as it is in Run.
					var r Result
					t.Run("case", func(t *testing.T) { m.runTape(t, flakyInput, false, nil, &r, nil, nil, nil) })
					if flakyExecs != 1 {
						t.Fatalf("the finding case ran %d executions; want 1", flakyExecs)
					}
					m.reportFailure(t, flakyInput, r.Failure, nil)
					dir := filepath.Join("testdata", "fuzz", m.Name)
					entries, err := os.ReadDir(dir)
					if err != nil || len(entries) != 1 {
						t.Fatalf("saved %v, %v; want one file", entries, err)
					}
					data, err := readCorpusFile(filepath.Join(dir, entries[0].Name()))
					if err != nil {
						t.Fatal(err)
					}
					f := m.exec1(data, nil, nil).Failure
					t.Logf("SAVED bubble=%v %s unshrunk=%v fails=%v", bubble, kind,
						bytes.Equal(data, flakyInput), f != nil && strings.HasPrefix(f.Message, "site A"))
				})
			}
		}
		return
	}
	out, _ := runChild(t, "^TestShrinkConfirmReport$")
	for _, bubble := range []bool{false, true} {
		for _, want := range []string{
			fmt.Sprintf("SAVED bubble=%v first unshrunk=true", bubble),
			fmt.Sprintf("SAVED bubble=%v switch unshrunk=true", bubble),
			fmt.Sprintf("SAVED bubble=%v seen unshrunk=false fails=true", bubble),
		} {
			if !strings.Contains(out, want) {
				t.Errorf("child output missing %q", want)
			}
		}
	}
	wantAll(t, out,
		"the failure did not reproduce in 4 replays",
		"where the input failed in 4 of 4",
		"kept the smaller input",
		fmt.Sprintf("failing input, not shrunk, %d bytes: %x", len(flakyInput), flakyInput))
	if t.Failed() {
		t.Logf("child output:\n%s", out)
	}
}
