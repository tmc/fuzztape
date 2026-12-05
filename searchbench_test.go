package fuzztape

import (
	"flag"
	"fmt"
	"slices"
	"testing"
)

var searchBench = flag.Bool("fuzztape.searchbench", false, "run the search cases-to-failure benchmark")

// This file holds planted bugs for Machine.Run's search: failures that need
// a specific op sequence and, in it, values that must agree with one
// another, which random inputs reach with negligible probability.

// A searchBug is a planted bug with its state type erased.
type searchBug struct {
	name string
	// cases returns the 1-based case at which the search Run uses first
	// fails with seed, or 0 if none of budget cases fails.
	cases func(seed int64, budget int) int
}

func newSearchBug[S any](name string, m Machine[S]) searchBug {
	return searchBug{name, func(seed int64, budget int) int { return casesToFailure(m, seed, budget) }}
}

// splicedBug is newSearchBug with span mutants made from the first case,
// as they are once a machine reports a T.Target score.
func splicedBug[S any](name string, m Machine[S]) searchBug {
	return searchBug{name + "/splice", func(seed int64, budget int) int {
		s := newSearch(seed, budget)
		s.spliceAlways = true
		return casesToFailureIn(m, s, budget)
	}}
}

// session is the state of staleToken: a login session whose token can be
// rotated, and resumed after a logout.
type session struct {
	logged    bool
	cur, prev int // 0 is no token
}

// staleToken fails when a session is resumed with a token a rotation
// replaced. The failure needs login, rotate, logout and resume in that
// order, with resume's token equal to login's. Tokens are opaque 64-bit
// values, so two ops drawing the same one by chance never happens.
func staleToken() Machine[*session] {
	tok := Gen[int](func(t *Tape) int { return int(t.Uint64()>>1) | 1 })
	return Machine[*session]{
		Init: func(*T) *session { return new(session) },
		Ops: []Op[*session]{
			when(NewOp("login", tok, func(t *T, s *session, v int) { s.logged, s.cur, s.prev = true, v, 0 }), func(s *session) bool { return !s.logged }),
			when(NewOp("rotate", tok, func(t *T, s *session, v int) { s.prev, s.cur = s.cur, v }), func(s *session) bool { return s.logged }),
			{Name: "logout", When: func(s *session) bool { return s.logged }, Apply: func(t *T, s *session) { s.logged = false }},
			when(NewOp("resume", tok, func(t *T, s *session, v int) {
				switch v {
				case s.cur:
					s.logged = true
				case s.prev:
					t.Fatalf("resumed with rotated-out token %d", v)
				}
			}), func(s *session) bool { return !s.logged && s.cur != 0 }),
		},
	}
}

// dupRecord fails when the same four-byte record is put twice. Records
// are four draws of one byte each, so equal records come from copying
// a whole put, not from copying any single value.
func dupRecord() Machine[*map[[4]int]bool] {
	rec := SliceOf(IntRange(0, 255), 4)
	return Machine[*map[[4]int]bool]{
		Init: func(*T) *map[[4]int]bool { m := map[[4]int]bool{}; return &m },
		Ops: []Op[*map[[4]int]bool]{
			NewOp("put", rec, func(t *T, s *map[[4]int]bool, v []int) {
				if len(v) != 4 {
					return
				}
				k := [4]int(v)
				if (*s)[k] {
					t.Fatalf("record %v stored twice", k)
				}
				(*s)[k] = true
			}),
			NewOp("get", rec, func(t *T, s *map[[4]int]bool, v []int) {}),
			{Name: "clear", Apply: func(t *T, s *map[[4]int]bool) { clear(*s) }},
		},
	}
}

// secretValue fails when an op sets the one value in 2^30 a check is
// looking for. Under armOn it reports how close the value came.
func secretValue(arm targetArm) Machine[*int] {
	const secret = 777_777_777
	return Machine[*int]{
		Init: func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			NewOp("set", IntRange(0, 1<<30), func(t *T, x *int, v int) { *x = v }),
			{Name: "nop", Apply: func(*T, *int) {}},
		},
		Check: func(t *T, x *int) {
			arm.report(t, -float64(max(*x-secret, secret-*x)), "closeness")
			if *x == secret {
				t.Fatalf("set the secret")
			}
		},
	}
}

// when returns op enabled only when f holds.
func when[S any](op Op[S], f func(S) bool) Op[S] {
	op.When = f
	return op
}

func searchBugs() []searchBug {
	return []searchBug{
		newSearchBug("retry>5", retryBug(5).machine(armOff)),
		splicedBug("retry>5", retryBug(5).machine(armOff)),
		newSearchBug("staleToken", staleToken()),
		splicedBug("staleToken", staleToken()),
		newSearchBug("dupRecord", dupRecord()),
		splicedBug("dupRecord", dupRecord()),
		newSearchBug("secret/on", secretValue(armOn)),
		newSearchBug("queue>30/on", queueBug(30).machine(armOn)),
		newSearchBug("retry>15/on", retryBug(15).machine(armOn)),
	}
}

// TestSearchBench measures cases to first failure for each planted bug.
// Run it with -fuzztape.searchbench.
func TestSearchBench(t *testing.T) {
	if !*searchBench {
		t.Skip("run with -fuzztape.searchbench")
	}
	const seeds = 40
	t.Logf("seeds 1..%d; median over found seeds (upper median)", seeds)
	t.Logf("| bug | budget | found | median cases |")
	t.Logf("|---|---|---|---|")
	for _, bug := range searchBugs() {
		for _, budget := range []int{100, 1000, 5000} {
			var found []int
			for seed := int64(1); seed <= seeds; seed++ {
				if n := bug.cases(seed, budget); n > 0 {
					found = append(found, n)
				}
			}
			med := "-"
			if len(found) > 0 {
				slices.Sort(found)
				med = fmt.Sprint(found[len(found)/2])
			}
			t.Logf("| %s | %d | %d/%d | %s |", bug.name, budget, len(found), seeds, med)
		}
	}
}
