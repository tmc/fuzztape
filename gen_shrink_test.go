package fuzztape

import (
	"math/rand"
	"testing"
)

func shrinkGenValue[V any](t *testing.T, g Gen[V], pred func(V) bool) (V, bool) {
	t.Helper()
	var last V
	m := Machine[struct{}]{
		Init: func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{Name: "prop", Apply: func(ft *T, _ struct{}) {
			v := g(ft.Tape)
			last = v
			if pred(v) {
				ft.Fatalf("fails")
			}
		}}},
		MaxOps: 1,
	}
	rng := rand.New(rand.NewSource(1))
	for range 10000 {
		data := make([]byte, 32+rng.Intn(64))
		rng.Read(data)
		res := m.Exec(data)
		if res.Failure != nil {
			shrunk, _ := m.shrink(t, data, res.Failure, nil)
			if m.Exec(shrunk).Failure == nil {
				t.Fatalf("shrunk input %x no longer fails", shrunk)
			}
			return last, true
		}
	}
	var zero V
	return zero, false
}

func TestIntRangeShrinksTowardZero(t *testing.T) {
	if got := IntRange(-1000, 1000)(New(nil)); got != 0 {
		t.Errorf("IntRange(-1000, 1000) zero tape = %d, want 0", got)
	}
	if got := IntRange(-1000, -10)(New(nil)); got != -10 {
		t.Errorf("IntRange(-1000, -10) zero tape = %d, want -10", got)
	}
	if got := IntRange(10, 1000)(New(nil)); got != 10 {
		t.Errorf("IntRange(10, 1000) zero tape = %d, want 10", got)
	}
	if got, ok := shrinkGenValue(t, IntRange(-1000, 1000), func(x int) bool { return x != 0 }); !ok || got != 1 {
		t.Errorf("IntRange(-1000, 1000) x!=0 shrank to %d (ok=%v), want 1", got, ok)
	}
	if got, ok := shrinkGenValue(t, IntRange(-1000, 1000), func(x int) bool { return x < -100 }); !ok || got != -101 {
		t.Errorf("IntRange(-1000, 1000) x<-100 shrank to %d (ok=%v), want -101", got, ok)
	}
	if got, ok := shrinkGenValue(t, IntRange(-1000, 1000), func(x int) bool { return x > 100 }); !ok || got != 101 {
		t.Errorf("IntRange(-1000, 1000) x>100 shrank to %d (ok=%v), want 101", got, ok)
	}
}

func TestFixedIntShrinksToThreshold(t *testing.T) {
	if got, ok := shrinkGenValue(t, Int64(), func(x int64) bool { return x > 100 }); !ok || got != 101 {
		t.Errorf("Int64() x>100 shrank to %d (ok=%v), want 101", got, ok)
	}
	if got, ok := shrinkGenValue(t, Int64(), func(x int64) bool { return x < -100 }); !ok || got != -101 {
		t.Errorf("Int64() x<-100 shrank to %d (ok=%v), want -101", got, ok)
	}
	if got, ok := shrinkGenValue(t, Uint64(), func(x uint64) bool { return x > 100 }); !ok || got != 101 {
		t.Errorf("Uint64() x>100 shrank to %d (ok=%v), want 101", got, ok)
	}
	if got, ok := shrinkGenValue(t, Int32(), func(x int32) bool { return x > 100 }); !ok || got != 101 {
		t.Errorf("Int32() x>100 shrank to %d (ok=%v), want 101", got, ok)
	}
}

func TestStringSpansShrinkToEmpty(t *testing.T) {
	type pair struct {
		s string
		n int
	}
	for _, tc := range []struct {
		name string
		sg   Gen[string]
	}{
		{"StringUTF8", StringUTF8(8)},
		{"StringASCII", StringASCII(8)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var last pair
			m := Machine[struct{}]{
				Init: func(*T) struct{} { return struct{}{} },
				Ops: []Op[struct{}]{{Name: "prop", Apply: func(ft *T, _ struct{}) {
					last = pair{s: tc.sg(ft.Tape), n: IntRange(0, 1000)(ft.Tape)}
					if last.n > 100 {
						ft.Fatalf("n=%d", last.n)
					}
				}}},
				MaxOps: 1,
			}
			rng := rand.New(rand.NewSource(1))
			empty, tested := 0, 0
			for tries := 0; tested < 10 && tries < 10000; tries++ {
				data := make([]byte, 32+rng.Intn(64))
				rng.Read(data)
				res := m.Exec(data)
				if res.Failure == nil || len(last.s) == 0 {
					continue
				}
				tested++
				shrunk, _ := m.shrink(t, data, res.Failure, nil)
				if m.Exec(shrunk).Failure == nil {
					t.Fatalf("shrunk input no longer fails")
				}
				if last.s == "" {
					empty++
				}
			}
			if empty != 10 {
				t.Errorf("%s: shrank to empty on %d/10 seeds, want 10/10 (last=%q)", tc.name, empty, last.s)
			}
		})
	}
}
