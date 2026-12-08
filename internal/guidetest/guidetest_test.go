package guidetest

import (
	"os"
	"sync"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/internal/guidetest/sut"
)

func child(t *testing.T) {
	if os.Getenv("FUZZTAPE_GUIDETEST") != "1" {
		t.Skip("run by fuzztape's guidance tests")
	}
}

func lockMachine() fuzztape.Machine[*sut.Lock] {
	return fuzztape.Machine[*sut.Lock]{
		Name: "lock",
		Init: func(*fuzztape.T) *sut.Lock { return new(sut.Lock) },
		Ops: []fuzztape.Op[*sut.Lock]{
			fuzztape.NewOp("turn", fuzztape.IntRange(0, 15), func(t *fuzztape.T, l *sut.Lock, key int) {
				if l.Turn(key) == 3 {
					t.Fatalf("lock open")
				}
			}),
		},
	}
}

func TestLock(t *testing.T) {
	child(t)
	lockMachine().Run(t, 3000)
}

func TestMagic(t *testing.T) {
	child(t)
	m := fuzztape.Machine[*sut.Lock]{
		Name: "magic",
		Init: func(*fuzztape.T) *sut.Lock { return new(sut.Lock) },
		Ops: []fuzztape.Op[*sut.Lock]{{Name: "try", Apply: func(t *fuzztape.T, l *sut.Lock) {
			if sut.Magic(t.Uint64()) {
				t.Fatalf("back door open")
			}
		}}},
	}
	m.Run(t, 500)
}

func TestParallel(t *testing.T) {
	child(t)
	var start sync.WaitGroup
	start.Add(2)
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start.Done()
			start.Wait()
			m := lockMachine()
			m.Name = ""
			m.Ops[0] = fuzztape.NewOp("turn", fuzztape.IntRange(0, 15), func(t *fuzztape.T, l *sut.Lock, key int) {
				l.Turn(key % 4)
			})
			m.Run(t, 3000)
		})
	}
}
