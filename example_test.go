package fuzztape_test

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/tmc/fuzztape"
)

// A Tape decodes a fuzz input front to back; reads past the end return
// zero values, so any prefix of an input is itself a valid input.
func Example() {
	tape := fuzztape.New([]byte{0x2a, 0x03})
	fmt.Println(tape.Byte())
	fmt.Println(tape.Bool())
	fmt.Println(tape.Byte()) // exhausted: zero value
	// Output:
	// 42
	// true
	// 0
}

// Generators compose over a tape; a zero (or exhausted) tape decodes to
// the simplest value each generator offers.
func ExampleGen() {
	size := fuzztape.IntRange(1, 8)
	sizes := fuzztape.SliceOf(size, 4)
	fmt.Println(sizes(fuzztape.New(nil)))
	fmt.Println(size(fuzztape.New([]byte{2}))) // selector 2 forces the upper boundary
	// Output:
	// []
	// 8
}

func ExamplePick() {
	tape := fuzztape.New(nil)
	fmt.Println(fuzztape.Pick(tape, []string{"open", "close", "reset"}))
	// Output:
	// open
}

// Weighted selects proportionally; a zero tape takes the first option
// with a positive weight.
func ExampleWeighted() {
	g := fuzztape.Weighted([]string{"read", "write"}, []int{1, 9})
	fmt.Println(g(fuzztape.New(nil)))
	// Output:
	// read
}

// Float64 skews toward the values that break arithmetic. Selector 6
// draws NaN, which a uniform bit pattern reaches vanishingly rarely.
func ExampleFloat64() {
	g := fuzztape.Float64()
	fmt.Println(g(fuzztape.New(nil)))
	fmt.Println(g(fuzztape.New([]byte{6})))
	// Output:
	// 0
	// NaN
}

// Int64 skews toward the boundaries of fixed-width arithmetic. Each
// draw reads a selector byte and an 8-byte payload: 0xa0 draws MinInt64
// and 0x80 draws -1: together, the one division that overflows.
func ExampleInt64() {
	g := fuzztape.Int64()
	tape := fuzztape.New([]byte{0xa0, 0, 0, 0, 0, 0, 0, 0, 0, 0x80})
	x, y := g(tape), g(tape)
	fmt.Println(x, y, x/y)
	// Output:
	// -9223372036854775808 -1 -9223372036854775808
}

// Uint64 draws the bit width itself as a boundary: a shift count of 64
// is where Go yields 0 and C is undefined.
func ExampleUint64() {
	g := fuzztape.Uint64()
	n := g(fuzztape.New([]byte{0xe1}))
	fmt.Println(n, uint64(1)<<n)
	// Output:
	// 64 0
}

// An op can draw its parameter through a generator, which keeps the
// value typed and lets the same draw drive a reference implementation.
func ExampleNewOp() {
	type queue struct{ xs []int }
	op := fuzztape.NewOp("push", fuzztape.IntRange(1, 100),
		func(t *fuzztape.T, q *queue, v int) { q.xs = append(q.xs, v) })
	fmt.Println(op.Name)
	// Output:
	// push
}

// NewRecordedOp renders the argument an op drew, so that a history says
// which value was used and not only which op ran. NewOp records no
// argument, because most argument types have no stable external form.
func ExampleNewRecordedOp() {
	type queue struct{ xs []int }
	m := fuzztape.Machine[*queue]{
		Init: func(*fuzztape.T) *queue { return new(queue) },
		Ops: []fuzztape.Op[*queue]{
			fuzztape.NewRecordedOp("push",
				func(t *fuzztape.Tape) int { return int(t.Byte()) },
				strconv.Itoa,
				func(_ *fuzztape.T, q *queue, v int) { q.xs = append(q.xs, v) }),
		},
		MaxOps: 2,
	}
	for _, r := range m.Exec([]byte{1, 5, 1, 8}).Records {
		fmt.Println(r.Name, r.Args)
	}
	// Output:
	// push 5
	// push 8
}

// An op built with OpOver picks its argument from the state, which a
// render function written before the state exists cannot see. The op
// names what it did with Record instead.
func ExampleT_RecordArgs() {
	type inbox struct{ unread []string }
	m := fuzztape.Machine[*inbox]{
		Init: func(*fuzztape.T) *inbox {
			return &inbox{unread: []string{"alice", "bob", "carol"}}
		},
		Ops: []fuzztape.Op[*inbox]{
			fuzztape.OpOver("read", func(b *inbox) []string { return b.unread },
				func(t *fuzztape.T, b *inbox, from string) {
					t.RecordArgs(from)
					b.unread = slices.DeleteFunc(b.unread, func(s string) bool { return s == from })
				}),
		},
		MaxOps: 2,
	}
	for _, r := range m.Exec([]byte{0, 1, 0, 1}).Records {
		fmt.Println(r.Name, r.Args)
	}
	// Output:
	// read bob
	// read carol
}

// Exec runs an input outside a test: it returns the decoded history and
// the first failure rather than reporting to a testing.T, which is what
// a corpus audit, a benchmark harness, or any other library consumer
// needs. It is the same execution Run and Fuzz drive, so an input means
// the same sequence either way.
func ExampleMachine_Exec() {
	m := fuzztape.Machine[*int]{
		Init: func(*fuzztape.T) *int { return new(int) },
		Ops: []fuzztape.Op[*int]{
			{Name: "inc", Apply: func(_ *fuzztape.T, n *int) { *n++ }},
		},
		Check: func(t *fuzztape.T, n *int) {
			if *n == 2 {
				t.Errorf("counter reached %d", *n)
			}
		},
		MaxOps: 3,
	}
	result := m.Exec([]byte{0, 0, 0})
	fmt.Println(len(result.Records), "ops")
	fmt.Printf("%s after op %d: %s\n", result.Failure.Phase, result.Failure.Op, result.Failure.Message)
	// Output:
	// 3 ops
	// check after op 1: counter reached 2
}

// Span marks the boundary of each step inside a hand-written generator
// or single-op loop, so shrinking can delete whole unused steps instead
// of only editing bytes within the op. Because [T] embeds [*Tape], Span
// is available on both.
func ExampleTape_Span() {
	m := fuzztape.Machine[struct{}]{
		Init: func(*fuzztape.T) struct{} { return struct{}{} },
		Ops: []fuzztape.Op[struct{}]{
			{Name: "loop", Apply: func(t *fuzztape.T, _ struct{}) {
				for !t.Done() {
					t.Span("step", func() {
						_ = t.IntN(4)
					})
				}
			}},
		},
		MaxOps: 1,
	}
	result := m.Exec([]byte{0, 1, 2, 3})
	// Span groups draws for shrinking. The public offsets still delimit one op.
	fmt.Println("splits:", result.Splits)
	// Output:
	// splits: [0 4]
}

// Hand-written struct, recursive, and optional generators use Tape.Span
// directly so the shrinker can delete or simplify individual fields and
// subtrees without reflection.
func ExampleTape_Span_recipes() {
	// Optional *int: zero tape yields nil.
	optInt := func(t *fuzztape.Tape) *int {
		if !t.Bool() {
			return nil
		}
		v := fuzztape.IntRange(0, 100)(t)
		return &v
	}

	// Struct built field by field with a span around each optional/variable field.
	type item struct {
		Name string
		Tag  *int
	}
	genItem := func(t *fuzztape.Tape) item {
		var it item
		t.Span("Name", func() { it.Name = fuzztape.StringASCII(8)(t) })
		t.Span("Tag", func() { it.Tag = optInt(t) })
		return it
	}

	// Recursive expression tree: zero tape terminates at a leaf.
	var genExpr func(t *fuzztape.Tape, depth int) string
	genExpr = func(t *fuzztape.Tape, depth int) string {
		if depth == 0 || t.IntN(3) == 0 {
			return strconv.Itoa(t.IntN(10))
		}
		var left, right string
		t.Span("left", func() { left = genExpr(t, depth-1) })
		t.Span("right", func() { right = genExpr(t, depth-1) })
		return "(" + left + "+" + right + ")"
	}

	// Date built from time.Date and Pick over zones.
	zones := []*time.Location{time.UTC, time.FixedZone("EST", -5*3600)}
	genDate := func(t *fuzztape.Tape) time.Time {
		year := fuzztape.IntRange(2020, 2030)(t)
		month := time.Month(fuzztape.IntRange(1, 12)(t))
		day := fuzztape.IntRange(1, 28)(t)
		loc := fuzztape.Pick(t, zones)
		return time.Date(year, month, day, 0, 0, 0, 0, loc)
	}

	it := genItem(fuzztape.New(nil))
	fmt.Printf("item=%q tag=%v expr=%s date=%s\n", it.Name, it.Tag, genExpr(fuzztape.New(nil), 3), genDate(fuzztape.New(nil)).Format(time.RFC3339))
	// Output:
	// item="" tag=<nil> expr=0 date=2020-01-01T00:00:00Z
}

// Shrink reduces a failing input without a testing.T. Here a stack
// overflows past three items, and an input of six ops that overflows it
// shrinks to four pushes of zero.
func ExampleMachine_Shrink() {
	m := fuzztape.Machine[*[]int]{
		Init: func(*fuzztape.T) *[]int { return new([]int) },
		Ops: []fuzztape.Op[*[]int]{
			fuzztape.NewRecordedOp("push", fuzztape.IntRange(0, 9), strconv.Itoa, func(t *fuzztape.T, s *[]int, v int) {
				*s = append(*s, v)
			}),
			{Name: "pop", Apply: func(t *fuzztape.T, s *[]int) {
				if len(*s) > 0 {
					*s = (*s)[:len(*s)-1]
				}
			}},
		},
		Check: func(t *fuzztape.T, s *[]int) {
			if len(*s) > 3 {
				t.Fatalf("overflow: %d items", len(*s))
			}
		},
	}
	data := []byte{0, 1, 0, 2, 1, 0, 1, 0, 2, 0, 1, 0, 2}
	fmt.Println(m.Exec(data).Failure)
	shrunk := m.Shrink(data, nil)
	r := m.Exec(shrunk)
	for _, rec := range r.Records {
		fmt.Println(rec.Name, rec.Args)
	}
	fmt.Println(r.Failure)
	// Output:
	// check (op 5): overflow: 4 items
	// push 0
	// push 0
	// push 0
	// push 0
	// check (op 3): overflow: 4 items
}

func ExampleMachine_ShrinkWithObserver() {
	m := fuzztape.Machine[struct{}]{
		Init: func(*fuzztape.T) struct{} { return struct{}{} },
		Ops:  []fuzztape.Op[struct{}]{{Name: "fail", Apply: func(t *fuzztape.T, _ struct{}) { t.Fatalf("failed") }}},
	}
	var history [][]byte
	small := m.ShrinkWithObserver([]byte{1, 2, 3}, nil, func(data []byte) {
		history = append(history, data)
	})
	fmt.Println(len(history) > 0 && slices.Equal(history[len(history)-1], small))
	// Output: true
}

// A foreign consumer — a subprocess, a C library — decodes the
// remaining bytes itself and reports how many it used, and Advance
// leaves the tape where its own reads would have.
func ExampleTape_Advance() {
	tape := fuzztape.New([]byte{1, 3, 'a', 'b', 'c', 7})
	op := tape.Byte()

	// The consumer reads a length byte and that many bytes.
	in := tape.Remaining()
	n := int(in[0])
	fmt.Printf("op %d consumes %q\n", op, in[1:1+n])
	tape.Advance(1 + n)

	fmt.Println(tape.Byte())
	// Output:
	// op 1 consumes "abc"
	// 7
}

// A replay token carries one input of a machine and the test that runs
// it. Passed to go test as -fuzztape.replay, it makes Run or Fuzz in
// that test run the input once, and fail if the input no longer selects
// the ops it selected when the token was made.
func ExampleMachine_EncodeReplayToken() {
	m := fuzztape.Machine[*int]{
		Init: func(*fuzztape.T) *int { return new(int) },
		Ops: []fuzztape.Op[*int]{
			{Name: "inc", Apply: func(_ *fuzztape.T, n *int) { *n++ }},
			{Name: "dec", Apply: func(_ *fuzztape.T, n *int) { *n-- }},
		},
	}
	tok := m.EncodeReplayToken("TestCounter/case0007", []byte{0, 1})
	fmt.Println("go test -run '^TestCounter$' -fuzztape.replay=" + tok)

	test, data, err := fuzztape.DecodeReplayToken(tok)
	fmt.Println(test, data, err)
	// Output:
	// go test -run '^TestCounter$' -fuzztape.replay=ft1_AQMAAAAAAAAAAAtUZXN0Q291bnRlcpp0cdt7IoGdAgIDaW5jA2RlYwIAAQIAAVjfaY0
	// TestCounter [0 1] <nil>
}
