package racesched_test

import (
	"strings"
	"testing"
	"time"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/racesched"
)

// execWithin runs m on data and fails t if it does not return within d.
func execWithin[S any](t *testing.T, m fuzztape.Machine[S], data []byte, d time.Duration) fuzztape.Result {
	t.Helper()
	done := make(chan fuzztape.Result, 1)
	go func() { done <- m.Exec(data) }()
	select {
	case r := <-done:
		return r
	case <-time.After(d):
		t.Fatalf("Exec did not return within %v", d)
		panic("unreachable")
	}
}

func opNames(r fuzztape.Result) string {
	var names []string
	for _, rec := range r.Records {
		names = append(names, rec.Name)
	}
	return strings.Join(names, " ")
}

type blocked struct {
	s  *racesched.Scheduler
	ch chan struct{}
}

func blockedMachine(ch chan struct{}) fuzztape.Machine[*blocked] {
	return racesched.Wrap(fuzztape.Machine[*blocked]{
		Init: func(t *fuzztape.T) *blocked {
			return &blocked{s: racesched.New(t), ch: ch}
		},
		Ops: []fuzztape.Op[*blocked]{
			{Name: "go", Apply: func(_ *fuzztape.T, b *blocked) { b.s.Go("recv", func() { <-b.ch }) }},
			{Name: "yield", Apply: func(_ *fuzztape.T, b *blocked) { b.s.Yield() }},
			racesched.StepOp("step", func(b *blocked) *racesched.Scheduler { return b.s }),
		},
	})
}

// TestYieldOnOpGoroutine checks that Yield called from an op fails the
// case rather than parking the op goroutine forever.
func TestYieldOnOpGoroutine(t *testing.T) {
	ch := make(chan struct{})
	defer close(ch)
	r := execWithin(t, blockedMachine(ch), []byte{1}, 10*time.Second)
	if got := opNames(r); got != "yield" {
		t.Fatalf("ops = %q, want %q", got, "yield")
	}
	if r.Failure == nil || !strings.Contains(r.Failure.Message, "Yield called while no scheduled goroutine is running") {
		t.Fatalf("Failure = %v, want Yield misuse", r.Failure)
	}
}

// TestStepTimeout checks that a released goroutine blocked outside the
// scheduler fails the case once the step timeout passes.
func TestStepTimeout(t *testing.T) {
	defer racesched.SetStepTimeout(100 * time.Millisecond)()
	ch := make(chan struct{})
	defer close(ch)
	r := execWithin(t, blockedMachine(ch), []byte{0, 2}, 10*time.Second)
	if got := opNames(r); got != "go step" {
		t.Fatalf("ops = %q, want %q", got, "go step")
	}
	if r.Failure == nil || !strings.Contains(r.Failure.Message, "recv#1 did not reach a scheduling point within 100ms") {
		t.Fatalf("Failure = %v, want step timeout", r.Failure)
	}
}

type locked struct {
	s  *racesched.Scheduler
	mu *racesched.Mutex
}

// lockedMachine returns a machine whose second op, named op, calls
// Mutex.Lock and Unlock, or just Unlock, from the op goroutine.
func lockedMachine(op string) fuzztape.Machine[*locked] {
	return racesched.Wrap(fuzztape.Machine[*locked]{
		Init: func(t *fuzztape.T) *locked {
			s := racesched.New(t)
			return &locked{s: s, mu: racesched.NewMutex(s)}
		},
		Ops: []fuzztape.Op[*locked]{
			{Name: "hold", Apply: func(_ *fuzztape.T, l *locked) {
				// The holder returns holding the Mutex, so an op's
				// Unlock would find it held.
				l.s.Go("holder", func() {
					l.mu.Lock()
					l.s.Yield()
				})
			}},
			{Name: op, Apply: func(_ *fuzztape.T, l *locked) {
				if op == "lock" {
					l.mu.Lock()
				}
				l.mu.Unlock()
			}},
			racesched.StepOp("step", func(l *locked) *racesched.Scheduler { return l.s }),
		},
	})
}

// TestLockOnOpGoroutine checks that Mutex.Lock called from an op fails
// the case. Contended, it would park the op goroutine forever;
// uncontended, it would take the history of the Mutex's last holder and
// order every goroutine the op later starts after it, hiding their
// races.
func TestLockOnOpGoroutine(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		ops  string
	}{
		{"uncontended", []byte{1}, "lock"},
		{"contended", []byte{0, 2, 0, 1}, "hold step lock"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := execWithin(t, lockedMachine("lock"), tt.data, 10*time.Second)
			if got := opNames(r); got != tt.ops {
				t.Fatalf("ops = %q, want %q", got, tt.ops)
			}
			if r.Failure == nil || !strings.Contains(r.Failure.Message, "Mutex.Lock called while no scheduled goroutine is running") {
				t.Fatalf("Failure = %v, want Lock misuse", r.Failure)
			}
		})
	}
}

// TestUnlockOnOpGoroutine checks that Mutex.Unlock called from an op
// fails the case, even when the Mutex is held.
func TestUnlockOnOpGoroutine(t *testing.T) {
	r := execWithin(t, lockedMachine("unlock"), []byte{0, 2, 0, 1}, 10*time.Second)
	if got, want := opNames(r), "hold step unlock"; got != want {
		t.Fatalf("ops = %q, want %q", got, want)
	}
	if r.Failure == nil || !strings.Contains(r.Failure.Message, "Mutex.Unlock called while no scheduled goroutine is running") {
		t.Fatalf("Failure = %v, want Unlock misuse", r.Failure)
	}
}
