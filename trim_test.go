package fuzztape

import (
	"math/rand"
	"testing"
)

// TestShrinkDropsUnreadTail checks that a shrunk input ends at the last
// byte its sequence read, under both shrinkers. Deleting a middle op's
// bytes can move the failure earlier without shortening the input, which
// used to leave bytes behind that no choice read. The choice shrinker
// leaves no such tail on the canary machine, so only the bytes run pins
// the trim.
func TestShrinkDropsUnreadTail(t *testing.T) {
	for _, shrinker := range []string{"choice", "bytes"} {
		t.Run(shrinker, func(t *testing.T) {
			t.Setenv(shrinkEnv, shrinker)
			checkShrinkDropsUnreadTail(t)
		})
	}
}

func checkShrinkDropsUnreadTail(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	shrunk := 0
	for shrunk < 20 {
		data := make([]byte, 16+rng.Intn(496))
		rng.Read(data)
		if canary.exec1(data, nil, nil).Failure == nil {
			continue
		}
		shrunk++
		out, _ := canary.shrink(t, data, nil, nil)
		log := new(choiceLog)
		if canary.exec1(out, nil, log).Failure == nil {
			t.Fatalf("shrunk input %x passes", out)
		}
		if end := log.consumed(); end != len(out) {
			t.Errorf("shrunk input %x: %d bytes, sequence read %d", out, len(out), end)
		}
	}
}

// TestShrinkDeletesOpsAfterBisection checks that no op of a shrunk input
// can be deleted. Value bisection can end an op early, so that its
// remaining bytes decode as a new op: here, zeroing the count of a
// three-element list splits one failing op into an empty list and a
// one-element list. The empty list then had to be deleted too, but
// deletion ran only before bisection.
func TestShrinkDeletesOpsAfterBisection(t *testing.T) {
	for _, shrinker := range []string{"choice", "bytes"} {
		t.Run(shrinker, func(t *testing.T) {
			t.Setenv(shrinkEnv, shrinker)
			m := Machine[struct{}]{
				Init: func(*T) struct{} { return struct{}{} },
				Ops: []Op[struct{}]{{
					Name: "list",
					Apply: func(t *T, _ struct{}) {
						for range t.IntN(4) {
							if v := t.IntN(256); v == 255 {
								t.Fatalf("got %d", v)
							}
						}
					},
				}},
			}
			// One op: a list of 3 elements, 0, 1 and 255.
			in := []byte{0, 2, 0, 1, 2}
			out, _ := m.shrink(t, in, nil, nil)
			res := m.exec1(out, nil, nil)
			if res.Failure == nil {
				t.Fatalf("shrunk input %x passes", out)
			}
			if n := len(res.Records); n != 1 {
				t.Errorf("shrunk input %x has %d ops, want 1", out, n)
			}
		})
	}
}

// TestShrinkKeepsFailingOp checks that the byte shrinker reaches the one
// failing op on a machine whose ops keep running after one fails. The
// ops after the failing one may fail the same way, so deleting the
// failing op used to be kept, and a shorter input of several ops
// replaced the one-op input.
func TestShrinkKeepsFailingOp(t *testing.T) {
	t.Setenv(shrinkEnv, "bytes")
	m := Machine[struct{}]{
		Init: func(*T) struct{} { return struct{}{} },
		Ops: []Op[struct{}]{{
			Name: "put",
			Apply: func(t *T, _ struct{}) {
				for range t.IntN(4) {
					if v := t.IntN(256); v == 255 {
						t.Fatalf("got %d", v)
					}
				}
			},
		}},
	}
	// Inputs the size Machine.Run makes, long enough to leave the
	// truncation phase bytes past the failing op.
	rng := rand.New(rand.NewSource(1))
	for shrunk := 0; shrunk < 20; {
		data := make([]byte, 2048+rng.Intn(1024))
		rng.Read(data)
		if m.exec1(data, nil, nil).Failure == nil {
			continue
		}
		shrunk++
		out, _ := m.shrink(t, data, nil, nil)
		res := m.exec1(out, nil, nil)
		if res.Failure == nil {
			t.Fatalf("shrunk input %x passes", out)
		}
		if n := len(res.Records); n != 1 {
			t.Errorf("shrunk %x to %x, which has %d ops, want 1", data, out, n)
		}
	}
}
