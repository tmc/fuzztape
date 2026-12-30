package fuzztape

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestShrinkNonMonotonicMinimize checks that minimizeChoices shrinks an
// integer choice through a periodic non-monotonic predicate (x%10 == 5)
// down to the exact minimum 5.
func TestShrinkNonMonotonicMinimize(t *testing.T) {
	var got int
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "prop",
			Apply: func(ft *T, _ struct{}) {
				x := IntRange(0, 1000)(ft.Tape)
				if x%10 == 5 {
					got = x
					ft.Fatalf("periodic hit %d", x)
				}
			},
		}},
	}
	in := slices.Concat(encInt(0, 1), encInt(325, 1001))
	out, _ := m.shrink(t, in, nil, nil)
	res := m.exec1(out, nil, nil)
	if res.Failure == nil {
		t.Fatalf("shrunk input passed")
	}
	if got != 5 {
		t.Fatalf("shrunk x = %d, want 5", got)
	}
}

// TestShrinkRedistributeCrossBound checks that redistribute moves value from
// an earlier integer choice to a later one even when their bounds differ.
func TestShrinkRedistributeCrossBound(t *testing.T) {
	var got [2]int
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "prop",
			Apply: func(ft *T, _ struct{}) {
				start := IntRange(0, 80)(ft.Tape)
				length := IntRange(1, 15)(ft.Tape)
				if start+length == 30 {
					got = [2]int{start, length}
					ft.Fatalf("end=%d", start+length)
				}
			},
		}},
	}
	in := slices.Concat(encInt(0, 1), encInt(28, 81), encInt(1, 15))
	out, _ := m.shrink(t, in, nil, nil)
	res := m.exec1(out, nil, nil)
	if res.Failure == nil {
		t.Fatalf("shrunk input passed")
	}
	if got != [2]int{15, 15} {
		t.Fatalf("shrunk (start, length) = %v, want [15 15]", got)
	}
}

// TestShrinkShiftSameBound checks that non-contiguous integer choices sharing
// a bound (such as interleaved struct fields) shift down together by a shared
// delta.
func TestShrinkShiftSameBound(t *testing.T) {
	var got [3]int
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "prop",
			Apply: func(ft *T, _ struct{}) {
				var starts [3]int
				for i := range starts {
					starts[i] = IntRange(0, 80)(ft.Tape)
					_ = IntRange(0, 4)(ft.Tape) // interleaved different-bound choice
				}
				if starts[1]-starts[0] == 3 && starts[2]-starts[1] == 3 {
					got = starts
					ft.Fatalf("step-3 chain %v", starts)
				}
			},
		}},
	}
	in := slices.Concat(
		encInt(0, 1),
		encInt(71, 81), encInt(2, 5),
		encInt(74, 81), encInt(2, 5),
		encInt(77, 81), encInt(2, 5),
	)
	out, _ := m.shrink(t, in, nil, nil)
	res := m.exec1(out, nil, nil)
	if res.Failure == nil {
		t.Fatalf("shrunk input passed")
	}
	if got != [3]int{0, 3, 6} {
		t.Fatalf("shrunk starts = %v, want [0 3 6]", got)
	}
}

// TestShrinkShiftPairs checks that two non-zero integer choices with different
// bounds (such as an interval length and a following start, or coupled legs of
// a balance) can decrease together by a shared delta.
func TestShrinkShiftPairs(t *testing.T) {
	var got [2]int
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "prop",
			Apply: func(ft *T, _ struct{}) {
				a := IntRange(0, 14)(ft.Tape)
				b := IntRange(0, 80)(ft.Tape)
				if b-a == 4 {
					got = [2]int{a, b}
					ft.Fatalf("diff4 (%d,%d)", a, b)
				}
			},
		}},
	}
	in := slices.Concat(encInt(0, 1), encInt(10, 15), encInt(14, 81))
	out, _ := m.shrink(t, in, nil, nil)
	res := m.exec1(out, nil, nil)
	if res.Failure == nil {
		t.Fatalf("shrunk input passed")
	}
	if got != [2]int{0, 4} {
		t.Fatalf("shrunk (a, b) = %v, want [0 4]", got)
	}
}

// TestShrinkShiftSuffixes checks that a suffix of k >= 3 non-zero integer
// choices across different bounds (such as an interval length coupled to all
// subsequent interval starts) can shift down together by a shared delta.
func TestShrinkShiftSuffixes(t *testing.T) {
	var got [3]int
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "prop",
			Apply: func(ft *T, _ struct{}) {
				l0 := IntRange(0, 14)(ft.Tape)
				s1 := IntRange(0, 80)(ft.Tape)
				s2 := IntRange(0, 80)(ft.Tape)
				if s1 == l0+1 && s2 == s1+1 {
					got = [3]int{l0, s1, s2}
					ft.Fatalf("chain (%d,%d,%d)", l0, s1, s2)
				}
			},
		}},
	}
	in := slices.Concat(encInt(0, 1), encInt(5, 15), encInt(6, 81), encInt(7, 81))
	out, _ := m.shrink(t, in, nil, nil)
	res := m.exec1(out, nil, nil)
	if res.Failure == nil {
		t.Fatalf("shrunk input passed")
	}
	if got != [3]int{0, 1, 2} {
		t.Fatalf("shrunk (l0, s1, s2) = %v, want [0 1 2]", got)
	}
}

// TestShrinkDeleteChoices checks that deleting contiguous ranges of choices
// shrinks unspanned recursive structures (such as an expression tree) by
// promoting a failing child subtree to the root.
func TestShrinkDeleteChoices(t *testing.T) {
	type expr struct {
		kind        int // 0=lit, 1=add, 2=sub, 3=div
		val         int
		left, right *expr
	}
	var draw func(tp *Tape, depth int) *expr
	draw = func(tp *Tape, depth int) *expr {
		if depth == 0 {
			return &expr{kind: 0, val: IntRange(1, 10)(tp)}
		}
		k := IntRange(0, 3)(tp)
		if k == 0 {
			return &expr{kind: 0, val: IntRange(1, 10)(tp)}
		}
		return &expr{kind: k, left: draw(tp, depth-1), right: draw(tp, depth-1)}
	}
	var eval func(e *expr) (int, bool)
	eval = func(e *expr) (int, bool) {
		switch e.kind {
		case 0:
			return e.val, false
		case 1:
			l, dz := eval(e.left)
			if dz {
				return 0, true
			}
			r, dz := eval(e.right)
			return l + r, dz
		case 2:
			l, dz := eval(e.left)
			if dz {
				return 0, true
			}
			r, dz := eval(e.right)
			return l - r, dz
		case 3:
			l, dz := eval(e.left)
			if dz {
				return 0, true
			}
			r, dz := eval(e.right)
			if dz || r == 0 {
				return 0, true
			}
			return l / r, false
		}
		return 0, false
	}
	var nodes func(e *expr) int
	nodes = func(e *expr) int {
		if e.kind == 0 {
			return 1
		}
		return 1 + nodes(e.left) + nodes(e.right)
	}

	gotNodes := 0
	m := Machine[struct{}]{
		MaxOps: 1,
		Init:   func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "prop",
			Apply: func(ft *T, _ struct{}) {
				e := draw(ft.Tape, 3)
				if _, dz := eval(e); dz {
					gotNodes = nodes(e)
					ft.Fatalf("div by zero (%d nodes)", gotNodes)
				}
			},
		}},
	}
	// Add(Lit(5), Div(Lit(1), Sub(Lit(1), Lit(1)))) = 7 nodes.
	in := slices.Concat(
		encInt(0, 1),
		encInt(1, 4),                // Add
		encInt(0, 4), encInt(4, 10), // Lit(5)
		encInt(3, 4),                // Div
		encInt(0, 4), encInt(0, 10), // Lit(1)
		encInt(2, 4),                // Sub
		encInt(0, 4), encInt(0, 10), // Lit(1)
		encInt(0, 4), encInt(0, 10), // Lit(1)
	)
	out, _ := m.shrink(t, in, nil, nil)
	res := m.exec1(out, nil, nil)
	if res.Failure == nil {
		t.Fatalf("shrunk input passed")
	}
	if gotNodes != 5 {
		t.Fatalf("shrunk AST nodes = %d, want 5", gotNodes)
	}
}

// TestShrinkLateDeletesOnly checks that near its deadline the shrinker
// only deletes ops: six pushes of 7 that overflow a stack of three
// shrink to four pushes, still of 7, in fewer attempts than a full
// shrink, which also lowers the values to 0.
func TestShrinkLateDeletesOnly(t *testing.T) {
	m := Machine[*[]int]{
		Init: func(*T) *[]int { return new([]int) },
		Ops: []Op[*[]int]{
			NewRecordedOp("push", IntRange(0, 9), strconv.Itoa, func(_ *T, s *[]int, v int) { *s = append(*s, v) }),
		},
		Check: func(t *T, s *[]int) {
			if len(*s) > 3 {
				t.Fatalf("overflow: %d items", len(*s))
			}
		},
	}
	var in []byte
	for range 6 {
		in = slices.Concat(in, encInt(0, 1), encInt(7, 10))
	}
	want := m.exec1(in, nil, nil).Failure
	if want == nil {
		t.Fatal("input passes")
	}
	shrink := func(late func() bool) (out []byte, attempts int) {
		attempt := func(d []byte, splits *[]int, log *choiceLog) bool {
			attempts++
			r := m.exec1(d, splits, log)
			if splits != nil && r.Failure != nil {
				*splits = (*splits)[:min(len(*splits), max(r.Failure.Op+1, 0))]
			}
			return want.sameAs(r.Failure)
		}
		return shrinkInput(in, attempt, func() bool { return false }, late, nil), attempts
	}
	args := func(d []byte) string {
		var out []string
		for _, r := range m.exec1(d, nil, nil).Records {
			out = append(out, r.Args)
		}
		return strings.Join(out, " ")
	}
	full, fullAttempts := shrink(nil)
	late, lateAttempts := shrink(func() bool { return true })
	if got := args(full); got != "0 0 0 0" {
		t.Errorf("full shrink = %q, want 0 0 0 0", got)
	}
	if got := args(late); got != "7 7 7 7" {
		t.Errorf("late shrink = %q, want 7 7 7 7: only deletions", got)
	}
	if lateAttempts >= fullAttempts {
		t.Errorf("late shrink made %d attempts, full %d; want fewer", lateAttempts, fullAttempts)
	}
	t.Logf("attempts: full %d, delete-only %d", fullAttempts, lateAttempts)
}

func TestShrinkWithObserver(t *testing.T) {
	for _, mode := range []string{"choices", "bytes"} {
		t.Run(mode, func(t *testing.T) {
			setShrink(t, mode)
			var current []byte
			m := Machine[struct{}]{
				Init: func(ft *T) struct{} {
					current = slices.Clone(ft.Tape.Remaining())
					return struct{}{}
				},
				Ops: []Op[struct{}]{{Name: "read", Apply: func(ft *T, _ struct{}) { ft.Tape.IntN(9) }}},
			}
			data := []byte{8, 7, 6, 5, 4, 3, 2, 1}
			var calls [][]byte
			fails := func(Result) bool {
				calls = append(calls, current)
				return len(current) >= 2
			}
			want := m.Shrink(slices.Clone(data), fails)
			plain := calls
			calls = nil
			last := slices.Clone(data)
			got := m.ShrinkWithObserver(data, fails, func(d []byte) {
				if !slices.Equal(d, current) || slices.Equal(last, d) || len(d) < 2 {
					t.Fatalf("reported %x after %x, current %x", d, last, current)
				}
				last = slices.Clone(d)
				clear(d)
			})
			if !slices.EqualFunc(calls, plain, slices.Equal[[]byte]) || !slices.Equal(got, want) || !slices.Equal(last, got) || slices.Equal(last, data) {
				t.Fatalf("got %x, last %x, want %x, calls %d vs %d", got, last, want, len(calls), len(plain))
			}
			for _, pred := range []func(Result) bool{nil, func(Result) bool { return false }} {
				m.ShrinkWithObserver(data, pred, func(d []byte) { t.Fatalf("accepted %x on passing input", d) })
			}
		})
	}
}

func TestShrinkHistory(t *testing.T) {
	for _, mode := range []string{"bytes", "choices"} {
		t.Run(mode, func(t *testing.T) {
			setShrink(t, mode)
			m := Machine[int]{
				MaxOps: 1,
				Init:   func(*T) int { return 0 },
				Ops:    []Op[int]{{Name: "fail", Apply: func(ft *T, _ int) { ft.Fatalf("failed") }}},
			}
			// An op needs a selector. Once it is zero only the unused tail
			// can be dropped. The observer owns the slice it receives.
			calls := 0
			got := m.ShrinkWithObserver([]byte{0, 9}, nil, func(d []byte) {
				calls++
				if !slices.Equal(d, []byte{0}) {
					t.Fatalf("accepted %x, want 00", d)
				}
				d[0] = 9
			})
			if calls != 1 || !slices.Equal(got, []byte{0}) {
				t.Fatalf("got %x in %d updates, want 00 in one", got, calls)
			}
			m.ShrinkWithObserver(got, nil, func(d []byte) { t.Fatalf("accepted unchanged input %x", d) })

			// Retain the history and replay it after the search.
			fails := func(r Result) bool {
				return r.Failure != nil && slices.Equal(r.Splits, []int{0, 1})
			}
			var history [][]byte
			got = m.ShrinkWithObserver([]byte{1, 2, 3}, fails, func(d []byte) {
				history = append(history, d)
			})
			if len(history) == 0 || !slices.Equal(got, history[len(history)-1]) {
				t.Fatalf("history %x, result %x", history, got)
			}
			for _, d := range history {
				if !fails(m.Exec(d)) {
					t.Fatalf("accepted input %x did not reproduce", d)
				}
			}
		})
	}
}
