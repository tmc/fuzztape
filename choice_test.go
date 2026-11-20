package fuzztape

import (
	"bytes"
	"fmt"
	"io/fs"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// decodeAll drives every Tape read and the generators built on them
// until the tape runs out, and returns a transcript of what it decoded.
// It is the decoder the identity test compares with recording on and
// off, so it reaches every kind of choice and every combinator that
// opens a span.
func decodeAll(t *Tape) []byte {
	bounds := []int{1, 2, 3, 7, 8, 100, 1 << 20, math.MaxInt}
	gens := []func(*Tape) any{
		func(t *Tape) any { return t.Byte() },
		func(t *Tape) any { return t.Bool() },
		func(t *Tape) any { return t.Uint64() },
		func(t *Tape) any { return t.IntN(bounds[int(t.Byte())%len(bounds)]) },
		func(t *Tape) any { return t.Bytes(9) },
		func(t *Tape) any { return IntRange(-5, 5)(t) },
		func(t *Tape) any {
			return OneOf(Const(7), IntRange(0, 3), Map(Int16(), func(v int16) int { return int(v) }))(t)
		},
		func(t *Tape) any { return SliceOf(Uint8(), 4)(t) },
		func(t *Tape) any { return SliceOf(SliceOf(boolGen, 2), 3)(t) },
		func(t *Tape) any { return Float64()(t) },
		func(t *Tape) any { return StringUTF8(3)(t) },
		func(t *Tape) any { return Weighted([]string{"a", "b", "c"}, []int{1, 0, 5})(t) },
		func(t *Tape) any { return Int64()(t) },
		func(t *Tape) any { return Duration(0, time.Second)(t) },
		func(t *Tape) any { return Pick(t, []int{10, 20, 30}) },
		func(t *Tape) any {
			n := min(len(t.Remaining()), 3)
			if n == 0 {
				t.Advance(1)
				return 0
			}
			t.Advance(n)
			return n
		},
	}
	var out bytes.Buffer
	for i := 0; i < 256 && !t.Done(); i++ {
		v := gens[t.IntN(len(gens))](t)
		fmt.Fprintf(&out, "%d %T %v\n", t.Pos(), v, v)
	}
	fmt.Fprintf(&out, "pos %d over %v\n", t.Pos(), t.overrun())
	return out.Bytes()
}

// boolGen is a Gen of the tape's own Bool, for decodeAll.
func boolGen(t *Tape) bool { return t.Bool() }

// identityInputs returns every file under a testdata directory in the
// module, plus a generated set weighted toward the small byte values
// that select boundary decodings.
func identityInputs(t *testing.T) map[string][]byte {
	t.Helper()
	in := make(map[string][]byte)
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "testdata") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		in[path] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(in) == 0 {
		t.Fatal("no testdata files found")
	}
	rng := rand.New(rand.NewSource(1))
	for i := range 2000 {
		data := make([]byte, rng.Intn(300))
		for j := range data {
			if rng.Intn(2) == 0 {
				data[j] = byte(rng.Intn(12))
			} else {
				data[j] = byte(rng.Intn(256))
			}
		}
		in[fmt.Sprintf("gen%04d", i)] = data
	}
	return in
}

// TestChoiceLogIdentity checks that recording does not change decoding,
// and that what it records describes the decoding: the choices partition
// the consumed input, and each one's bytes decode alone to its value.
func TestChoiceLogIdentity(t *testing.T) {
	inputs := identityInputs(t)
	var files, choices, overs int
	kinds := make(map[choiceKind]int)
	for name, data := range inputs {
		if !strings.HasPrefix(name, "gen") {
			files++
		}
		off := New(data)
		want := decodeAll(off)
		on := New(data)
		on.log = new(choiceLog)
		got := decodeAll(on)
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: decoding differs with the log on:\noff:\n%s\non:\n%s", name, want, got)
		}
		checkLog(t, name, data, on)
		choices += len(on.log.choices)
		for _, c := range on.log.choices {
			kinds[c.kind]++
			if c.over {
				overs++
			}
		}
	}
	t.Logf("%d inputs (%d testdata files), %d choices, %d overrun, by kind %v", len(inputs), files, choices, overs, kinds)
	for k := range choiceKind(len(choiceKindNames)) {
		if kinds[k] == 0 {
			t.Errorf("no %v choice decoded: the identity check never covered it", k)
		}
	}
}

// checkLog checks the invariants of the log a decoding of data left on tape.
func checkLog(t *testing.T, name string, data []byte, tape *Tape) {
	t.Helper()
	l := tape.log
	pos := 0
	for i, c := range l.choices {
		if c.off != pos {
			t.Fatalf("%s: choice %d starts at %d, want %d (choices must partition the input)", name, i, c.off, pos)
		}
		pos += c.n
		alone := New(data[c.off : c.off+c.n])
		if v := decodeChoice(alone, c); v != c.value {
			t.Fatalf("%s: choice %d %v decodes alone to %d, recorded %d", name, i, c.kind, v, c.value)
		}
		if alone.overrun() != c.over {
			t.Fatalf("%s: choice %d over = %v, decoding alone overran = %v", name, i, c.over, alone.overrun())
		}
	}
	if pos != tape.Pos() {
		t.Fatalf("%s: choices cover %d bytes, tape consumed %d", name, pos, tape.Pos())
	}
	if len(l.open) != 0 {
		t.Fatalf("%s: %d spans left open", name, len(l.open))
	}
	for i, s := range l.spans {
		if s.start > s.end || s.end > len(l.choices) {
			t.Fatalf("%s: span %d %q has range [%d,%d) of %d choices", name, i, s.label, s.start, s.end, len(l.choices))
		}
	}
}

// decodeChoice decodes one choice of c's kind and bound from t.
func decodeChoice(t *Tape, c choice) uint64 {
	switch c.kind {
	case byteChoice:
		return uint64(t.Byte())
	case boolChoice:
		if t.Bool() {
			return 1
		}
		return 0
	case intNChoice:
		return uint64(t.IntN(int(c.bound)))
	case uint64Choice:
		return t.Uint64()
	case bytesChoice:
		return uint64(len(t.Bytes(int(c.bound))))
	case rawBytesChoice:
		t.Advance(int(c.bound))
		return uint64(t.Pos())
	}
	panic("unknown choice kind")
}

func TestChoiceLogAllocs(t *testing.T) {
	data := make([]byte, 4096)
	rand.New(rand.NewSource(2)).Read(data)
	for i := range data {
		if i%3 == 0 {
			data[i] %= 8
		}
	}
	tape := New(data)
	gen := OneOf(IntRange(0, 9), Map(Int64(), func(v int64) int { return int(v) }), Const(3))
	f := Float64()
	allocs := testing.AllocsPerRun(100, func() {
		tape.pos, tape.over = 0, false
		for !tape.Done() {
			tape.startSpan("op")
			tape.Byte()
			tape.Bool()
			tape.IntN(5)
			tape.Uint64()
			gen(tape)
			f(tape)
			tape.endSpan()
			tape.closeSpans(tape.depth())
			_ = tape.mark()
		}
	})
	if allocs != 0 {
		t.Errorf("decoding with the log off allocated %v times per run, want 0", allocs)
	}
}

func TestEncodeChoice(t *testing.T) {
	values := []uint64{0, 1, 2, 3, 4, 5, 7, 8, 9, 15, 16, 17, 63, 64, 99, 100, 255, 256, 1 << 20, math.MaxInt64 - 1, math.MaxInt64, math.MaxUint64 - 1, math.MaxUint64}
	cases := []choice{
		{kind: byteChoice},
		{kind: boolChoice},
		{kind: uint64Choice},
		{kind: bytesChoice, bound: 0},
		{kind: bytesChoice, bound: 5},
		{kind: bytesChoice, bound: 300},
	}
	for _, n := range []uint64{1, 2, 3, 4, 5, 8, 9, 16, 17, 100, 256, 1 << 20, math.MaxInt64} {
		cases = append(cases, choice{kind: intNChoice, bound: n})
	}
	var ok, refused int
	for _, c := range cases {
		for _, v := range values {
			enc, encodable := encodeChoice(c, v)
			if !encodable {
				refused++
				if representable(c, v) {
					t.Errorf("encodeChoice(%v bound %d, %d) refused a representable value", c.kind, c.bound, v)
				}
				continue
			}
			ok++
			tape := New(enc)
			if got := decodeChoice(tape, c); got != v {
				t.Errorf("decode(encodeChoice(%v bound %d, %d) = %x) = %d", c.kind, c.bound, v, enc, got)
			}
			if tape.Pos() != len(enc) || tape.overrun() {
				t.Errorf("encodeChoice(%v bound %d, %d) = %x: decoding consumed %d bytes, overran %v", c.kind, c.bound, v, enc, tape.Pos(), tape.overrun())
			}
		}
	}
	t.Logf("%d values encoded and round-tripped, %d refused", ok, refused)
}

// representable reports whether the decoding of c's kind and bound can
// yield v at all.
func representable(c choice, v uint64) bool {
	switch c.kind {
	case byteChoice:
		return v <= 0xff
	case boolChoice:
		return v <= 1
	case uint64Choice:
		return true
	case intNChoice:
		return v < c.bound
	case bytesChoice:
		return v <= c.bound
	}
	return false
}

// TestEncodeIntNShortest checks that every boundary value encodes to the
// one selector byte that decodes to it.
func TestEncodeIntNShortest(t *testing.T) {
	for _, n := range []int{1, 2, 3, 5, 8, 100, math.MaxInt} {
		for sel := range 4 {
			v := New([]byte{byte(sel)}).IntN(n)
			enc, ok := encodeIntN(nil, uint64(n), uint64(v))
			if !ok || len(enc) != 1 {
				t.Errorf("encodeIntN(%d, %d) = %x, %v; want one selector byte", n, v, enc, ok)
			}
		}
	}
}

func TestSpans(t *testing.T) {
	tape := New([]byte{1, 2, 3, 4, 5})
	tape.log = new(choiceLog)
	tape.startSpan("a")
	tape.Byte()
	tape.startSpan("b")
	tape.Byte()
	tape.startSpan("c")
	tape.Byte()
	tape.closeSpans(1) // c and b unwound, a still open
	tape.Byte()
	tape.endSpan()
	tape.Byte()
	want := []span{
		{label: "a", start: 0, end: 4, depth: 0},
		{label: "b", start: 1, end: 3, depth: 1},
		{label: "c", start: 2, end: 3, depth: 2},
	}
	if !slices.Equal(tape.log.spans, want) {
		t.Errorf("spans = %+v, want %+v", tape.log.spans, want)
	}
}

// spanMachine is a machine whose ops reach every way an op can end:
// applied, rejected after drawing, failed by Fatalf, and panicked.
func spanMachine() Machine[*[]int] {
	return Machine[*[]int]{
		Init: func(t *T) *[]int {
			s := SliceOf(IntRange(0, 9), 2)(t.Tape)
			return &s
		},
		Ops: []Op[*[]int]{
			NewOp("push", IntRange(0, 9), func(t *T, s *[]int, v int) { *s = append(*s, v) }),
			NewRecordedOp("pushMany", SliceOf(OneOf(IntRange(0, 3), Const(5)), 3), func(v []int) string { return fmt.Sprint(v) },
				func(t *T, s *[]int, v []int) { *s = append(*s, v...) }),
			{Name: "pop", Apply: func(t *T, s *[]int) {
				if t.Bool() && len(*s) == 0 {
					t.Rejectf("empty")
				}
				if len(*s) > 0 {
					*s = (*s)[:len(*s)-1]
				}
			}},
			{Name: "check", Apply: func(t *T, s *[]int) {
				if t.IntN(50) == 49 {
					t.Fatalf("drew 49 with %d elements", len(*s))
				}
			}},
			{Name: "boom", Apply: func(t *T, s *[]int) {
				if t.Byte() == 0xff {
					panic("boom")
				}
			}},
		},
	}
}

// TestChoiceLogMachineIdentity checks that a machine executes the same
// with a log attached, and that the log's top-level spans are Init's
// and then its ops': one per record, labelled with its name, starting
// at its split.
func TestChoiceLogMachineIdentity(t *testing.T) {
	m := spanMachine()
	var failed, panicked, ops int
	for name, data := range identityInputs(t) {
		var offSplits, onSplits []int
		off := m.exec1(data, &offSplits, nil)
		log := new(choiceLog)
		on := m.exec1(data, &onSplits, log)
		if !slices.Equal(off.Records, on.Records) || !slices.Equal(offSplits, onSplits) || fmt.Sprint(off.Failure) != fmt.Sprint(on.Failure) {
			t.Fatalf("%s: execution differs with the log on:\noff: %+v %v %v\non:  %+v %v %v", name, off.Records, offSplits, off.Failure, on.Records, onSplits, on.Failure)
		}
		if off.Failure != nil {
			failed++
			if strings.Contains(off.Failure.Message, "panicked") {
				panicked++
			}
			if !off.Failure.sameAs(on.Failure) {
				t.Fatalf("%s: failure identity differs with the log on", name)
			}
		}
		if len(log.open) != 0 {
			t.Fatalf("%s: %d spans left open after %v", name, len(log.open), on.Failure)
		}
		if s := log.spans[0]; s.label != "Init" || s.depth != 0 || s.start != 0 {
			t.Fatalf("%s: first span is %+v, want the Init span", name, s)
		}
		var top []span
		for _, s := range log.spans[1:] {
			if s.depth == 0 {
				top = append(top, s)
			}
		}
		if len(top) != len(on.Records) {
			t.Fatalf("%s: %d top-level spans, %d records", name, len(top), len(on.Records))
		}
		ops += len(top)
		for i, s := range top {
			if s.label != on.Records[i].Name {
				t.Fatalf("%s: span %d labelled %q, record is %q", name, i, s.label, on.Records[i].Name)
			}
			if s.start >= s.end {
				t.Fatalf("%s: op span %d %q is empty; it must hold at least the choice that selected it", name, i, s.label)
			}
			if c := log.choices[s.start]; c.off != onSplits[i] || c.kind != intNChoice {
				t.Fatalf("%s: op span %d starts at a %v choice at offset %d, split is %d", name, i, c.kind, c.off, onSplits[i])
			}
		}
	}
	t.Logf("%d op spans checked; %d inputs failed the machine, %d of them by panicking", ops, failed, panicked)
	if panicked == 0 || failed == panicked {
		t.Error("the inputs did not both panic and call Fatalf: an unwinding path was not checked")
	}
}

func TestGenSpans(t *testing.T) {
	// SliceOf of length 2 (IntN(4): selector 4, then 8 bytes of 2),
	// whose elements are OneOf branch 0 (selector 0), then IntRange
	// drawing 1 (selector 1).
	data := []byte{4, 2, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1}
	tape := New(data)
	tape.log = new(choiceLog)
	got := SliceOf(OneOf(IntRange(0, 3), Const(9)), 3)(tape)
	if !slices.Equal(got, []int{1, 1}) {
		t.Fatalf("decoded %v, want [1 1]", got)
	}
	want := []span{
		{label: "SliceOf", start: 0, end: 5, depth: 0},
		{label: "elem", start: 1, end: 3, depth: 1},
		{label: "OneOf", start: 1, end: 3, depth: 2},
		{label: "elem", start: 3, end: 5, depth: 1},
		{label: "OneOf", start: 3, end: 5, depth: 2},
	}
	if !slices.Equal(tape.log.spans, want) {
		t.Errorf("spans:\ngot  %+v\nwant %+v", tape.log.spans, want)
	}

	tape = New([]byte{5})
	tape.log = new(choiceLog)
	Map(IntRange(0, 9), func(v int) int { return -v })(tape)
	if want := []span{{label: "Map", start: 0, end: 1}}; !slices.Equal(tape.log.spans, want) {
		t.Errorf("Map spans = %+v, want %+v", tape.log.spans, want)
	}
}

func TestDrawReport(t *testing.T) {
	data := []byte{
		0,                         // Init: SliceOf length 0
		4, 2, 0, 0, 0, 0, 0, 0, 0, // op 0: pop
		1,                         // pop's Bool: true, on an empty slice, so rejected
		4, 3, 0, 0, 0, 0, 0, 0, 0, // op 1: check
		2, // check's IntN(50): 49, so failed
	}
	m := spanMachine()
	log := &choiceLog{sites: []site{}}
	res := m.exec1(data, nil, log)
	got := regexp.MustCompile(`choice_test\.go:\d+`).ReplaceAllString(drawReport(data, log, res), "choice_test.go:N")
	want := `fuzztape: draws (2 ops, 5 choices, 21 bytes):
	Init
	  SliceOf
	    @0    intN(3) = 0  choice_test.go:N  | s := SliceOf(IntRange(0, 9), 2)(t.Tape)
	op 0 pop (rejected: empty)
	  @1    intN(5) = 2
	  @10   bool = true  choice_test.go:N  | if t.Bool() && len(*s) == 0 {
	op 1 check (failed)
	  @11   intN(5) = 3
	  @20   intN(50) = 49  choice_test.go:N  | if t.IntN(50) == 49 {
	failure: apply: drew 49 with 0 elements`
	if _, file, _, _ := runtime.Caller(0); !filepath.IsAbs(file) {
		// Under -trimpath the report cannot read its source lines.
		want = regexp.MustCompile(`  \| .*`).ReplaceAllString(want, "")
	}
	if got != want {
		t.Errorf("drawReport:\n%s\nwant:\n%s", got, want)
	}
}

// TestDrawsIncludesShrunkNotes checks that the draws report lists what
// the reported input logged with T.Logf.
func TestDrawsIncludesShrunkNotes(t *testing.T) {
	m := Machine[struct{}]{
		Init: func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{
			{Name: "check", Apply: func(ft *T, _ struct{}) {
				v := ft.IntN(100)
				ft.Logf("drew value=%d", v)
				if v >= 10 {
					ft.Fatalf("too big: %d", v)
				}
			}},
		},
		MaxOps: 1,
	}
	// Byte 0 selects op 0, byte 2 selects boundary 99 for IntN(100).
	report, _ := m.draws(t, []byte{0, 2})
	if !strings.Contains(report, "\n\tnotes:\n\t  drew value=99") {
		t.Errorf("draws report missing the Logf note:\n%s", report)
	}
}
