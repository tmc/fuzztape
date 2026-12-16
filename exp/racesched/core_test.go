package racesched_test

import (
	"sync/atomic"
	"testing"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/sched"
)

// coreLazy is lazy initialization checked without a lock: the flag is
// atomic, but two callers can both see it clear and both write cfg.
type coreLazy struct {
	s     *sched.Scheduler
	done  atomic.Bool
	cfg   int
	racy  int // schedules in which both callers passed the check
	inits atomic.Int32
}

func (l *coreLazy) get() int {
	if !l.done.Load() {
		if l.inits.Add(1) == 2 {
			l.racy++
		}
		l.s.Yield()
		l.cfg = 42
		l.done.Store(true)
	}
	return l.cfg
}

func TestCoreSchedHidesRace(t *testing.T) {
	var racy, cases int
	m := fuzztape.Machine[*coreLazy]{
		Bubble: true,
		Init: func(t *fuzztape.T) *coreLazy {
			l := &coreLazy{}
			l.s = sched.New(t)
			t.Cleanup(func() {
				cases++
				if l.racy > 0 {
					racy++
				}
			})
			return l
		},
		Ops: []fuzztape.Op[*coreLazy]{
			{Name: "get", Apply: func(_ *fuzztape.T, l *coreLazy) { l.s.Go("get", func() { l.get() }) }},
			sched.StepOp("step", func(l *coreLazy) *sched.Scheduler { return l.s }),
		},
		Check: func(t *fuzztape.T, l *coreLazy) {
			if l.cfg != 0 && l.cfg != 42 {
				t.Fatalf("cfg = %d", l.cfg)
			}
		},
	}
	m.Run(t, 500)
	if racy == 0 {
		t.Fatalf("no case ran the racy interleaving; the test shows nothing")
	}
	t.Logf("%d of %d cases ran the racy interleaving; none failed", racy, cases)
}
