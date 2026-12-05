package linear_test

import (
	"fmt"

	"github.com/tmc/fuzztape/linear"
)

// Check searches for a sequential order of overlapping operations that
// respects real-time intervals and the reference step function.
func ExampleCheck() {
	var h linear.History[int, int]
	w := h.Start("write", 1)
	r := h.Start("read", 0)
	r.Done(1)
	w.Done(0)

	step := func(state, in, out int) (int, bool) {
		if in != 0 {
			return in, out == 0
		}
		return state, out == state
	}
	order, ok := linear.Check(&h, 0, step)
	fmt.Println(ok, order)
	// Output:
	// true [write read]
}

// A withdrawal that never returned may still have taken effect. Expect
// names the result it would have returned, so the search can place it.
func ExampleOp_Expect() {
	withdraw := func(balance, amount int, ok bool) (int, bool) {
		if balance >= amount {
			return balance - amount, ok
		}
		return balance, !ok
	}

	var h linear.History[int, bool]
	pending := h.Start("withdraw50", 50) // the caller timed out
	pending.Expect(true)
	w := h.Start("withdraw70", 70)
	w.Done(false) // only possible if the 50 came out first

	order, ok := linear.Check(&h, 100, withdraw)
	fmt.Println(ok, order)
	// Output:
	// true [withdraw50 withdraw70]
}
