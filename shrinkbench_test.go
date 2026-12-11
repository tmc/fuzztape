package fuzztape

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// This file holds a benchmark of planted bugs for the shrinker. Each case is
// a Machine whose minimal failing case is known by construction, written as
// the decoded op sequence it must shrink to: op names and drawn values, in
// the order "fewest ops, then smallest values". Minimality is judged on that
// decoded form rather than on bytes, because two shrinkers may reach the
// same values through different encodings.
//
// The failing inputs are found the way Machine.Run finds them, from fixed
// seeds, so every shrinker sees the same inputs.

// A benchCase is a planted bug with its type parameter erased, so that
// cases over different state types fit in one table.
type benchCase struct {
	name string
	// want is the rendered decoding of the minimal failing case.
	want string
	// minimal is a hand-encoded input that decodes to want.
	minimal []byte
	// passing holds inputs one step smaller than minimal — one op fewer,
	// or one value lower — each of which must pass.
	passing [][]byte
	// larger is a failing input that is not minimal.
	larger []byte

	exec   func(data []byte) Result
	shrink func(t *testing.T, data []byte) []byte
	// key returns the shrink order key of data's decoding.
	key func(data []byte) shrinkKey
	// execs returns the number of executions since the last call, by
	// counting Init.
	execs func() int
}

// newBenchCase wraps m, counting its executions.
func newBenchCase[S any](name, want string, m Machine[S], minimal, larger []byte, passing ...[]byte) benchCase {
	n := 0
	init := m.Init
	m.Init = func(t *T) S { n++; return init(t) }
	return benchCase{
		name:    name,
		want:    want,
		minimal: minimal,
		passing: passing,
		larger:  larger,
		exec:    func(data []byte) Result { return m.exec1(data, nil, nil) },
		shrink:  func(t *testing.T, data []byte) []byte { out, _ := m.shrink(t, data, nil, nil); return out },
		key: func(data []byte) shrinkKey {
			log := new(choiceLog)
			m.exec1(data, nil, log)
			return keyOf(log, data)
		},
		execs: func() int { c := n; n = 0; return c },
	}
}

// useShrinker makes shrink use the default shrinker for the rest of t, or
// with choices false the byte passes alone.
func useShrinker(t *testing.T, choices bool) {
	if choices {
		setShrink(t, "choices")
	} else {
		setShrink(t, "bytes")
	}
}

// render returns the decoded op sequence of res: each op as name(args),
// or name alone for an op that records no argument, with a rejected op
// marked by a trailing "!".
func render(res Result) string {
	var ops []string
	for _, r := range res.Records {
		s := r.Name
		if r.Args != "" {
			s += "(" + r.Args + ")"
		}
		if r.Outcome == Rejected {
			s += "!"
		}
		ops = append(ops, s)
	}
	return strings.Join(ops, " ")
}

// encInt returns the bytes Tape.IntN(n) decodes to v.
func encInt(v, n int) []byte {
	switch {
	case v == 0:
		return []byte{0}
	case v == min(1, n-1):
		return []byte{1}
	case v == n-1:
		return []byte{2}
	}
	b := []byte{4, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint64(b[1:], uint64(v))
	return b
}

// cat concatenates byte slices.
func cat(bs ...[]byte) []byte { return slices.Concat(bs...) }

func benchCases() []benchCase {
	str := func(v int) string { return fmt.Sprint(v) }

	// An integer at or above a threshold, from a wide range: the byte
	// shrinker must find 1000 inside an 8-byte uniform draw.
	const wide = 1 << 20
	bigint := Machine[*int]{
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewRecordedOp("push", IntRange(0, wide), str, func(t *T, _ *int, v int) {
				if v >= 1000 {
					t.Fatalf("pushed %d", v)
				}
			}),
		},
	}

	// Two ops whose arguments must be equal: put(k) then get(k), k != 0.
	type kv struct{ keys map[int]bool }
	match := Machine[*kv]{
		Init: func(*T) *kv { return &kv{keys: map[int]bool{}} },
		Ops: []Op[*kv]{
			NewRecordedOp("put", IntRange(0, 255), str, func(_ *T, s *kv, k int) { s.keys[k] = true }),
			NewRecordedOp("get", IntRange(0, 255), str, func(t *T, s *kv, k int) {
				if k != 0 && s.keys[k] {
					t.Fatalf("stale read of %d", k)
				}
			}),
		},
	}

	// A sorted list whose insert appends anything above 10 instead of
	// placing it: the violation needs an element above 10 inserted after a
	// larger one, which is at minimum 12 then 11.
	type list struct{ xs []int }
	sorted := Machine[*list]{
		Init: func(*T) *list { return new(list) },
		Ops: []Op[*list]{
			NewRecordedOp("insert", IntRange(0, 1000), str, func(_ *T, s *list, x int) {
				if x > 10 {
					s.xs = append(s.xs, x)
					return
				}
				i, _ := slices.BinarySearch(s.xs, x)
				s.xs = slices.Insert(s.xs, i, x)
			}),
		},
		Check: func(t *T, s *list) {
			if !slices.IsSorted(s.xs) {
				t.Fatalf("unsorted: %v", s.xs)
			}
		},
	}

	// Only the first and last op matter: open as the very first op, and a
	// close anywhere after it. Everything between is noise to delete.
	type file struct {
		n      int
		opened bool
	}
	firstLast := Machine[*file]{
		Init: func(*T) *file { return new(file) },
		Ops: []Op[*file]{
			{Name: "noop", Apply: func(_ *T, s *file) { s.n++ }},
			NewRecordedOp("write", IntRange(0, 100), str, func(_ *T, s *file, _ int) { s.n++ }),
			{Name: "open", Apply: func(_ *T, s *file) {
				s.opened = s.opened || s.n == 0
				s.n++
			}},
			{Name: "close", Apply: func(t *T, s *file) {
				if s.opened {
					t.Fatalf("close after open")
				}
				s.n++
			}},
		},
	}

	// A value inside a nested SliceOf.
	nested := Machine[*int]{
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewRecordedOp("put", SliceOf(SliceOf(IntRange(0, 100), 4), 4), func(v [][]int) string { return fmt.Sprint(v) },
				func(t *T, _ *int, v [][]int) {
					for _, in := range v {
						for _, x := range in {
							if x >= 50 {
								t.Fatalf("element %d", x)
							}
						}
					}
				}),
		},
	}

	// A OneOf branch choice: only the third branch, at 5 or above, fails.
	branch := func(p string) Gen[string] {
		return Map(IntRange(0, 9), func(v int) string { return p + fmt.Sprint(v) })
	}
	oneOf := Machine[*int]{
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewRecordedOp("put", OneOf(branch("a"), branch("b"), branch("c")), func(s string) string { return s },
				func(t *T, _ *int, v string) {
					if v[0] == 'c' && v[1] >= '5' {
						t.Fatalf("branch %s", v)
					}
				}),
		},
	}

	// Two adjacent values that must sum past 1000 with neither above 600:
	// the minimum lowers the first to 401 only by raising the second to
	// 600, which a pass that minimizes each value alone cannot reach.
	type pair struct{ prev, n int }
	pairSum := Machine[*pair]{
		Init: func(*T) *pair { return new(pair) },
		Ops: []Op[*pair]{
			NewRecordedOp("add", IntRange(0, 1000), str, func(t *T, s *pair, v int) {
				if s.n > 0 && s.prev+v > 1000 && s.prev <= 600 && v <= 600 {
					t.Fatalf("sum %d+%d", s.prev, v)
				}
				s.prev = v
				s.n++
			}),
		},
	}

	// A byte run: any byte at or above 0x80 in a written blob.
	blob := Machine[*int]{
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewRecordedOp("write", Gen[[]byte](func(t *Tape) []byte { return t.Bytes(16) }), func(b []byte) string { return fmt.Sprintf("%x", b) },
				func(t *T, _ *int, b []byte) {
					for _, c := range b {
						if c >= 0x80 {
							t.Fatalf("high byte %#x", c)
						}
					}
				}),
		},
	}

	// An overflow that needs a capacity of at least 3 and one push past it.
	type buf struct {
		cap, n int
		set    bool
	}
	capacity := Machine[*buf]{
		Init: func(*T) *buf { return new(buf) },
		Ops: []Op[*buf]{
			{
				Name: "setcap",
				When: func(s *buf) bool { return !s.set },
				Apply: func(t *T, s *buf) {
					s.cap, s.set = IntRange(0, 10)(t.Tape), true
					t.record(str(s.cap))
				},
			},
			{
				Name: "push",
				When: func(s *buf) bool { return s.set },
				Apply: func(t *T, s *buf) {
					if s.n++; s.n > s.cap && s.cap >= 3 {
						t.Fatalf("overflow at %d", s.n)
					}
				},
			},
		},
	}

	// Three true booleans in a row.
	type run struct{ n int }
	bools := Machine[*run]{
		Init: func(*T) *run { return new(run) },
		Ops: []Op[*run]{
			NewRecordedOp("flip", Gen[bool]((*Tape).Bool), func(b bool) string { return fmt.Sprint(b) }, func(t *T, s *run, b bool) {
				if !b {
					s.n = 0
					return
				}
				if s.n++; s.n == 3 {
					t.Fatalf("three in a row")
				}
			}),
		},
	}

	// Two ops whose slices must differ in length, one of at least two
	// elements: the minimum puts the shorter first, which only reordering
	// whole ops reaches once each slice is minimal.
	type lens struct{ seen []int }
	order := Machine[*lens]{
		Init: func(*T) *lens { return new(lens) },
		Ops: []Op[*lens]{
			NewRecordedOp("add", SliceOf(IntRange(0, 9), 3), func(v []int) string { return fmt.Sprint(v) },
				func(t *T, s *lens, v []int) {
					for _, n := range s.seen {
						if n >= 1 && len(v) >= 1 && max(n, len(v)) >= 2 && n != len(v) {
							t.Fatalf("lengths %d and %d", n, len(v))
						}
					}
					s.seen = append(s.seen, len(v))
				}),
		},
	}

	op := []byte{0} // selects the only enabled op, or op 0 of several
	return []benchCase{
		newBenchCase("int>=1000", "push(1000)", bigint,
			cat(op, encInt(1000, wide+1)),
			cat(op, encInt(5000, wide+1)),
			cat(op, encInt(999, wide+1))),
		newBenchCase("arg-match", "put(1) get(1)", match,
			cat(op, encInt(1, 256), []byte{1}, encInt(1, 256)),
			cat(op, encInt(9, 256), []byte{1}, encInt(9, 256)),
			cat([]byte{1}, encInt(1, 256)),
			cat(op, encInt(1, 256), []byte{1}, encInt(2, 256)),
			cat(op, encInt(0, 256), []byte{1}, encInt(0, 256))),
		newBenchCase("sorted", "insert(12) insert(11)", sorted,
			cat(op, encInt(12, 1001), op, encInt(11, 1001)),
			cat(op, encInt(500, 1001), op, encInt(20, 1001)),
			cat(op, encInt(11, 1001), op, encInt(11, 1001)),
			cat(op, encInt(12, 1001), op, encInt(10, 1001))),
		newBenchCase("first-last", "open close", firstLast,
			[]byte{4, 2, 0, 0, 0, 0, 0, 0, 0, 2},
			cat([]byte{4, 2, 0, 0, 0, 0, 0, 0, 0}, op, []byte{2}),
			[]byte{2},
			cat(op, []byte{4, 2, 0, 0, 0, 0, 0, 0, 0, 2})),
		newBenchCase("nested", "put([[50]])", nested,
			cat(op, []byte{1, 1}, encInt(50, 101)),
			cat(op, []byte{1, 2}, encInt(3, 101), encInt(77, 101)),
			cat(op, []byte{1, 1}, encInt(49, 101))),
		newBenchCase("oneof", "put(c5)", oneOf,
			cat(op, []byte{2}, encInt(5, 10)),
			cat(op, []byte{2}, encInt(8, 10)),
			cat(op, []byte{2}, encInt(4, 10)),
			cat(op, []byte{1}, encInt(5, 10))),
		newBenchCase("pair-sum", "add(401) add(600)", pairSum,
			cat(op, encInt(401, 1001), op, encInt(600, 1001)),
			cat(op, encInt(550, 1001), op, encInt(590, 1001)),
			cat(op, encInt(400, 1001), op, encInt(600, 1001)),
			cat(op, encInt(401, 1001), op, encInt(599, 1001))),
		newBenchCase("blob", "write(80)", blob,
			cat(op, []byte{1, 0x80}),
			cat(op, []byte{4, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0}),
			cat(op, []byte{1, 0x7f})),
		newBenchCase("capacity", "setcap(3) push push push push", capacity,
			cat(op, encInt(3, 11), op, op, op, op),
			cat(op, encInt(6, 11), op, op, op, op, op, op, op),
			cat(op, encInt(3, 11), op, op, op),
			cat(op, encInt(2, 11), op, op, op, op)),
		newBenchCase("order", "add([0]) add([0 0])", order,
			[]byte{0, 1, 0, 0, 3, 0, 0},
			[]byte{0, 3, 0, 0, 0, 1, 0},
			[]byte{0, 1, 0, 0, 1, 0},
			[]byte{0, 0, 0, 3, 0, 0}),
		newBenchCase("bools", "flip(true) flip(true) flip(true)", bools,
			[]byte{0, 1, 0, 1, 0, 1},
			[]byte{0, 1, 0, 0, 0, 1, 0, 1, 0, 1},
			[]byte{0, 1, 0, 1},
			[]byte{0, 1, 0, 1, 0, 0}),
	}
}

// TestBenchCases checks each planted bug's known minimum: the hand-encoded
// minimal input decodes to want and fails, every input one step smaller
// passes, and a larger failing input does not render as want. A case whose
// minimum is wrong would score every shrinker against the wrong target.
func TestBenchCases(t *testing.T) {
	for _, c := range benchCases() {
		t.Run(c.name, func(t *testing.T) {
			res := c.exec(c.minimal)
			if res.Failure == nil {
				t.Fatalf("minimal input %x passed; want failure", c.minimal)
			}
			if got := render(res); got != c.want {
				t.Errorf("minimal input %x decodes to %q; want %q", c.minimal, got, c.want)
			}
			for _, p := range c.passing {
				if res := c.exec(p); res.Failure != nil {
					t.Errorf("smaller input %x (%s) failed: %v", p, render(res), res.Failure)
				}
			}
			res = c.exec(c.larger)
			if res.Failure == nil {
				t.Errorf("larger input %x passed; want failure", c.larger)
			}
			if got := render(res); got == c.want {
				t.Errorf("larger input %x decodes to the minimum %q", c.larger, got)
			}
		})
	}
}

// benchSeeds is the number of failing inputs each case is shrunk from.
const benchSeeds = 10

// failingInputs returns n failing inputs for c, generated as Machine.Run
// generates them, from fixed seeds.
func failingInputs(t *testing.T, c benchCase, n int) [][]byte {
	var out [][]byte
	rng := rand.New(rand.NewSource(1))
	for tries := 0; len(out) < n; tries++ {
		if tries == 100000 {
			t.Fatalf("%s: %d failing inputs in %d tries; want %d", c.name, len(out), tries, n)
		}
		data := make([]byte, 16+rng.Intn(496))
		rng.Read(data)
		if c.exec(data).Failure != nil {
			out = append(out, data)
		}
	}
	return out
}

// A shrinkRun is one shrink of one failing input.
type shrinkRun struct {
	in, out  []byte
	ops      int
	drawn    string
	attempts int
	elapsed  time.Duration
	minimal  bool
}

// runShrinks shrinks benchSeeds failing inputs of c, with the choice-level
// shrinker or the byte-level one, checking that each result still fails
// the same way as the input it came from.
func runShrinks(t *testing.T, c benchCase, choices bool) []shrinkRun {
	useShrinker(t, choices)
	var runs []shrinkRun
	for _, in := range failingInputs(t, c, benchSeeds) {
		want := c.exec(in).Failure
		c.execs()
		start := time.Now()
		out := c.shrink(t, in)
		elapsed := time.Since(start)
		attempts := c.execs()
		res := c.exec(out)
		if !want.sameAs(res.Failure) {
			t.Errorf("%s: shrunk %x to %x, which fails as %v; want %v", c.name, in, out, res.Failure, want)
		}
		if choices && c.key(in).less(c.key(out)) {
			t.Errorf("%s: choice shrinker grew %x to %x", c.name, in, out)
		}
		runs = append(runs, shrinkRun{
			in:       in,
			out:      out,
			ops:      len(res.Records),
			drawn:    render(res),
			attempts: attempts,
			elapsed:  elapsed,
			minimal:  render(res) == c.want,
		})
	}
	return runs
}

// TestShrinkBench shrinks every planted bug's failing inputs with the byte
// shrinker and the choice shrinker, and logs a table for each: final size
// and op count, attempts, and wall time as medians over the seeds, and how
// many reached the known minimum. Run it with -v to see the tables; it
// asserts only that shrinking preserves the failure.
func TestShrinkBench(t *testing.T) {
	for _, mode := range []struct {
		name    string
		choices bool
	}{{"bytes", false}, {"choices", true}} {
		t.Run(mode.name, func(t *testing.T) { shrinkBench(t, mode.choices) })
	}
}

func shrinkBench(t *testing.T, choices bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "%-11s %7s %6s %5s %8s %9s  %s\n", "case", "min", "bytes", "ops", "attempts", "time", "drawn (seed 0)")
	total := 0
	for _, c := range benchCases() {
		runs := runShrinks(t, c, choices)
		k := 0
		for _, r := range runs {
			if r.minimal {
				k++
			}
			t.Logf("%s: %d->%d bytes, %d attempts, %v: %s [%x]", c.name, len(r.in), len(r.out), r.attempts, r.elapsed, r.drawn, r.out)
		}
		total += k
		med := func(f func(shrinkRun) int) int {
			v := make([]int, len(runs))
			for i, r := range runs {
				v[i] = f(r)
			}
			slices.Sort(v)
			return v[len(v)/2]
		}
		fmt.Fprintf(&b, "%-11s %4d/%-2d %6d %5d %8d %9v  %s\n", c.name, k, len(runs),
			med(func(r shrinkRun) int { return len(r.out) }),
			med(func(r shrinkRun) int { return r.ops }),
			med(func(r shrinkRun) int { return r.attempts }),
			time.Duration(med(func(r shrinkRun) int { return int(r.elapsed) })).Round(time.Microsecond),
			runs[0].drawn)
	}
	fmt.Fprintf(&b, "minimum reached: %d of %d", total, len(benchCases())*benchSeeds)
	t.Logf("shrink benchmark (medians over %d seeds per case)\n%s", benchSeeds, b.String())
}

// TestChoiceShrinkMinimum checks that the choice shrinker reaches each
// planted bug's known minimum from at least 9 of 10 seeds, in no more bytes
// than the hand encoding of it.
func TestChoiceShrinkMinimum(t *testing.T) {
	for _, c := range benchCases() {
		k := 0
		var missed []string
		for _, r := range runShrinks(t, c, true) {
			if r.minimal && len(r.out) > len(c.minimal) {
				t.Errorf("%s: choice shrinker reached the minimum in %d bytes, %x; want at most %d", c.name, len(r.out), r.out, len(c.minimal))
			}
			if r.minimal {
				k++
			} else {
				missed = append(missed, r.drawn)
			}
		}
		if k < benchSeeds-1 {
			t.Errorf("%s: choice shrinker reached %q from %d of %d seeds; missed with %q", c.name, c.want, k, benchSeeds, missed)
		}
	}
}

// TestShrinkEnv checks that the choice shrinker is the default and that
// -fuzztape.shrink=bytes selects the byte passes alone, which on the
// int>=1000 case stop short of push(1000): the IntN encoding of 2^20 is
// shorter in bytes, so the byte passes prefer it.
func TestShrinkSetting(t *testing.T) {
	c := benchCases()[0]
	if c.name != "int>=1000" {
		t.Fatalf("first bench case is %s, want int>=1000", c.name)
	}
	in := failingInputs(t, c, 1)[0]
	for _, tt := range []struct {
		env     string
		minimal bool
	}{
		{"choices", true},
		{"bytes", false},
	} {
		setShrink(t, tt.env)
		got := render(c.exec(c.shrink(t, in)))
		if (got == c.want) != tt.minimal {
			t.Errorf("-fuzztape.shrink=%s: shrunk to %s; want minimum %s: %v", tt.env, got, c.want, tt.minimal)
		}
	}
}

func TestShrinkKeyLess(t *testing.T) {
	key := func(data string, values ...uint64) shrinkKey { return shrinkKey{values: values, data: []byte(data)} }
	tests := []struct {
		name string
		a, b shrinkKey
		want bool
	}{
		{"fewer choices", key("xxxx", 9), key("x", 0, 0), true},
		{"more choices", key("x", 0, 0), key("xxxx", 9), false},
		{"smaller value", key("xxxxxxxxx", 1000), key("x", 1<<20), true},
		{"later value", key("", 1, 2), key("", 1, 3), true},
		{"fewer bytes", key("ab", 1), key("abc", 1), true},
		{"smaller bytes", key("aa", 1), key("ab", 1), true},
		{"equal", key("ab", 1), key("ab", 1), false},
	}
	for _, tt := range tests {
		if got := tt.a.less(tt.b); got != tt.want {
			t.Errorf("%s: less = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// twoSites is a machine with failures at three sites, and ops that make
// different numbers of choices. Sites B and C fire on a(0) and c(0, 0),
// edits every value pass tries, and a(0) is smaller than site A's minimum
// in the choice order, so a shrinker that crossed from one failure to
// another would land there. It was written after the passes were, and
// they were not tuned on it.
func twoSites() benchCase {
	type st struct{ b int }
	pair := func(t *Tape) [2]int { return [2]int{IntRange(0, 10)(t), IntRange(0, 10)(t)} }
	m := Machine[*st]{
		Init: func(*T) *st { return new(st) },
		Ops: []Op[*st]{
			NewRecordedOp("a", IntRange(0, 100), func(v int) string { return fmt.Sprint(v) }, func(t *T, s *st, v int) {
				if v == 0 {
					t.Fatalf("site B")
				}
				if s.b > 0 && v >= 70 {
					t.Fatalf("site A: %d", v)
				}
			}),
			{Name: "b", Apply: func(_ *T, s *st) { s.b++ }},
			NewRecordedOp("c", pair, func(v [2]int) string { return fmt.Sprint(v[0], v[1]) }, func(t *T, _ *st, v [2]int) {
				if v == [2]int{} {
					t.Fatalf("site C")
				}
			}),
			NewRecordedOp("d", func(t *Tape) []byte { return t.Bytes(4) }, func(b []byte) string { return fmt.Sprintf("%x", b) },
				func(*T, *st, []byte) {}),
		},
	}
	return newBenchCase("two-sites", "b a(70)", m, []byte{1, 0, 4, 70, 0, 0, 0, 0, 0, 0, 0}, nil)
}

// TestShrinkIdentity shrinks 200 inputs that fail at site A of twoSites
// with both shrinkers, and checks that every result still fails at site A.
// It logs how many reached the minimum, as a case held out from tuning.
func TestShrinkIdentity(t *testing.T) {
	c := twoSites()
	if res := c.exec(c.minimal); res.Failure == nil || render(res) != c.want {
		t.Fatalf("minimal input decodes to %q, failure %v; want %q to fail", render(res), res.Failure, c.want)
	}
	var ins [][]byte
	rng := rand.New(rand.NewSource(2))
	for len(ins) < 200 {
		data := make([]byte, 16+rng.Intn(496))
		rng.Read(data)
		if f := c.exec(data).Failure; f != nil && f.format == "site A: %d" {
			ins = append(ins, data)
		}
	}
	for _, choices := range []bool{false, true} {
		useShrinker(t, choices)
		reached, attempts := 0, 0
		start := time.Now()
		for _, in := range ins {
			want := c.exec(in).Failure
			c.execs()
			out := c.shrink(t, in)
			attempts += c.execs()
			res := c.exec(out)
			if !want.sameAs(res.Failure) {
				t.Errorf("choices=%v: shrunk %x to %x (%s), which fails as %v; want %v", choices, in, out, render(res), res.Failure, want)
			}
			if render(res) == c.want {
				reached++
			}
		}
		t.Logf("choices=%v: minimum %q reached %d of %d, %d attempts, %v", choices, c.want, reached, len(ins), attempts, time.Since(start).Round(time.Millisecond))
	}
}

// bubbleCases are planted bugs in Bubble machines: one found through
// virtual time, one through a goroutine the sequence leaves blocked,
// which only the bubble's exit check reports.
func bubbleCases() []struct {
	name, want string
	m          Machine[*int]
} {
	str := func(v int) string { return fmt.Sprint(v) }
	noop := Op[*int]{Name: "noop", Apply: func(*T, *int) {}}
	sleep := Machine[*int]{
		Bubble: true,
		Init:   func(*T) *int { return new(int) },
		Ops: []Op[*int]{noop,
			NewRecordedOp("sleep", IntRange(0, 1<<20), str, func(t *T, _ *int, ms int) {
				start := time.Now()
				time.Sleep(time.Duration(ms) * time.Millisecond)
				if time.Since(start) >= time.Second {
					t.Fatalf("slept %v", time.Since(start))
				}
			}),
		},
	}
	leak := Machine[*int]{
		Bubble: true,
		Init:   func(*T) *int { return new(int) },
		Ops: []Op[*int]{noop,
			NewRecordedOp("spawn", IntRange(0, 100), str, func(_ *T, _ *int, v int) {
				if v >= 50 {
					ch := make(chan int)
					go func() { <-ch }()
				}
			}),
		},
	}
	return []struct {
		name, want string
		m          Machine[*int]
	}{
		{"bubble-sleep", "sleep(1000)", sleep},
		{"bubble-leak", "spawn(50)", leak},
	}
}

// TestChoiceShrinkBubble shrinks seeded failing inputs of Bubble machines
// with both shrinkers in a child process, where the failing subtests the
// seeding runs report cannot fail this test, and checks that the
// choice shrinker keeps each failure and reaches its known minimum.
func TestChoiceShrinkBubble(t *testing.T) {
	const seeds = 5
	if os.Getenv("FUZZTAPE_CANARY") == "1" {
		for _, c := range bubbleCases() {
			run := func(m Machine[*int], data []byte) Result {
				var r Result
				t.Run("run", func(t *testing.T) { m.runTape(t, data, false, nil, &r, nil, nil, nil) })
				return r
			}
			rng := rand.New(rand.NewSource(1))
			for found := 0; found < seeds; {
				in := make([]byte, 16+rng.Intn(496))
				rng.Read(in)
				want := run(c.m, in).Failure
				if want == nil {
					continue
				}
				found++
				for _, choices := range []bool{false, true} {
					useShrinker(t, choices)
					out, _ := c.m.shrink(t, in, nil, nil)
					res := run(c.m, out)
					t.Logf("BUBBLE %s choices=%v same=%v minimal=%v bytes=%d drawn=%q",
						c.name, choices, want.sameAs(res.Failure), render(res) == c.want, len(out), render(res))
				}
			}
		}
		return
	}
	out, _ := runChild(t, "^TestChoiceShrinkBubble$")
	n := 0
	reached := map[string]int{}
	for line := range strings.SplitSeq(out, "\n") {
		_, after, ok := strings.Cut(line, "BUBBLE ")
		if !ok {
			continue
		}
		n++
		f := strings.Fields(after)
		if !strings.Contains(after, "same=true") {
			t.Errorf("shrinking changed the failure: %s", after)
		}
		if strings.Contains(after, "minimal=true") {
			reached[f[0]+" "+f[1]]++
		}
		t.Log(after)
	}
	if n != 2*2*seeds {
		t.Fatalf("child logged %d shrinks; want %d; output:\n%s", n, 2*2*seeds, out)
	}
	for _, c := range bubbleCases() {
		if k := reached[c.name+" choices=true"]; k < seeds {
			t.Errorf("%s: choice shrinker reached %q from %d of %d seeds", c.name, c.want, k, seeds)
		}
		t.Logf("%s: minimum reached bytes %d/%d, choices %d/%d", c.name, reached[c.name+" choices=false"], seeds, reached[c.name+" choices=true"], seeds)
	}
}

// TestLockstepShrink checks that coupled k-variable constraints (k=3 and k=4)
// shrink to their exact known minima via lockstep window shifting.
func TestLockstepShrink(t *testing.T) {
	t.Run("ordered-triple", func(t *testing.T) {
		g := IntRange(0, 1000)
		var got [3]int
		m := Machine[struct{}]{
			MaxOps: 1,
			Init:   func(*T) struct{} { return struct{}{} },
			Ops: []Op[struct{}]{{
				Name: "prop",
				Apply: func(ft *T, _ struct{}) {
					a, b, c := g(ft.Tape), g(ft.Tape), g(ft.Tape)
					if !(a < b && b < c) {
						ft.Rejectf("unordered")
						return
					}
					if a >= 100 && c-a <= 30 {
						got = [3]int{a, b, c}
						ft.Fatalf("tight triple (%d,%d,%d)", a, b, c)
					}
				},
			}},
		}
		in := slices.Concat(encInt(0, 1), encInt(658, 1001), encInt(673, 1001), encInt(688, 1001))
		out, _ := m.shrink(t, in, nil, nil)
		res := m.exec1(out, nil, nil)
		if res.Failure == nil {
			t.Fatalf("shrunk input passed")
		}
		if got != [3]int{100, 101, 102} {
			t.Fatalf("shrunk triple = %v, want [100 101 102]", got)
		}
	})
	t.Run("ordered-quad", func(t *testing.T) {
		g := IntRange(0, 500)
		var got [4]int
		m := Machine[struct{}]{
			MaxOps: 1,
			Init:   func(*T) struct{} { return struct{}{} },
			Ops: []Op[struct{}]{{
				Name: "prop",
				Apply: func(ft *T, _ struct{}) {
					a, b, c, d := g(ft.Tape), g(ft.Tape), g(ft.Tape), g(ft.Tape)
					if !(a < b && b < c && c < d) {
						ft.Rejectf("unordered")
						return
					}
					if a >= 50 && d-a <= 40 {
						got = [4]int{a, b, c, d}
						ft.Fatalf("tight quad (%d,%d,%d,%d)", a, b, c, d)
					}
				},
			}},
		}
		in := slices.Concat(encInt(0, 1), encInt(233, 501), encInt(234, 501), encInt(256, 501), encInt(257, 501))
		out, _ := m.shrink(t, in, nil, nil)
		res := m.exec1(out, nil, nil)
		if res.Failure == nil {
			t.Fatalf("shrunk input passed")
		}
		if got != [4]int{50, 51, 52, 53} {
			t.Fatalf("shrunk quad = %v, want [50 51 52 53]", got)
		}
	})
}

// setShrink sets -fuzztape.shrink to v for the rest of t.
func setShrink(t *testing.T, v string) {
	t.Helper()
	old := *shrinkFlag
	t.Cleanup(func() { *shrinkFlag = old })
	if err := shrinkFlag.Set(v); err != nil {
		t.Fatal(err)
	}
}
