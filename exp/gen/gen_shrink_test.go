package gen

import (
	"math/rand"
	"testing"

	"github.com/tmc/fuzztape"
)

func shrinkGenValue[V any](t *testing.T, g fuzztape.Gen[V], pred func(V) bool) (V, bool) {
	t.Helper()
	var last V
	m := fuzztape.Machine[struct{}]{
		Init: func(*fuzztape.T) struct{} { return struct{}{} },
		Ops: []fuzztape.Op[struct{}]{{Name: "prop", Apply: func(ft *fuzztape.T, _ struct{}) {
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
			shrunk := m.Shrink(data, nil)
			if m.Exec(shrunk).Failure == nil {
				t.Fatalf("shrunk input %x no longer fails", shrunk)
			}
			return last, true
		}
	}
	var zero V
	return zero, false
}
