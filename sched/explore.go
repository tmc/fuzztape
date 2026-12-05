package sched

import (
	"cmp"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/tmc/fuzztape"
)

// Explore runs a finite goroutine workload under every ordering of
// dependent operations. It returns the number of schedules executed.
// A schedule that fails ends t, as [synctest.Test] does, so no schedule
// runs after it. Call it from an ordinary test, outside a synctest
// bubble.
//
// Each schedule gets a fresh bubble. start sets up fresh state, starts
// workers with [Scheduler.Go], and returns an optional function to check
// the state after they finish. Use the *testing.T passed to start for
// assertions and cleanups inside the bubble. Leave Step and Settle to
// Explore. Workers can start other workers. They must run to a yield or
// return on each release and behave deterministically on replay.
//
// An operation is the segment from a release until the worker next yields
// or returns. Its label is the worker's name unless [Scheduler.YieldAt]
// supplied another label. dependent must be a deterministic, symmetric
// relation. Return true whenever swapping two workers' operations could
// change their effects, their ability to run, or any observation under
// test (including a failure). When in doubt, return true. Operations
// of one worker always stay in program order.
//
// With nil dependent, Explore runs every schedule. Otherwise it uses
// dynamic partial-order reduction to cover every trace up to swaps of
// adjacent independent operations. It may run a trace more than once.
func Explore(t *testing.T, dependent func(a, b string) bool, start func(*testing.T, *Scheduler) func()) int {
	t.Helper()
	x := search{dependent: dependent}
	for runs := 1; ; runs++ {
		synctest.Test(t, func(t *testing.T) {
			s := New(fuzztape.NewT(t, nil))
			check := start(t, s)
			x.run(t, s)
			if check != nil {
				check()
			}
		})
		if !x.next() {
			return runs
		}
	}
}

// search follows Flanagan and Godefroid's dynamic partial-order reduction
// (POPL 2005). Its backtrack set starts with one awake worker and grows
// into a persistent set as later conflicting operations are discovered.
// It keeps only the current DFS path and replays program state from start.
type search struct {
	dependent func(a, b string) bool
	path      []point
}

type point struct {
	enabled []alternative // sorted by worker ID, like Scheduler.parked
	pick    int           // index of the selected worker
	fork    int           // path length at the preceding point with two or more choices
}

type alternative struct {
	id        int
	op        string
	backtrack bool // explore this worker on return to the prefix
	sleep     bool // this transition was explored here or at an ancestor
}

// run replays the prefix selected by next, then explores one new suffix.
func (x *search) run(t *testing.T, s *Scheduler) {
	t.Helper()
	synctest.Wait()
	steps := 0
	for i, p := range x.path {
		if !p.matches(s.parked) {
			t.Fatalf("sched: different workers or operation labels replaying step %d", i+1)
		}
		s.release(p.pick)
		steps++
	}
	for len(s.parked) > 0 {
		if steps++; steps > maxSteps {
			t.Fatalf("sched: still scheduling after %d steps; a goroutine yields without making progress\nschedule: %s",
				maxSteps, s.String())
		}
		if !x.extend(s.parked) {
			// All remaining workers are asleep. Finish this run without
			// adding branches. The check and the run count still include it.
			for len(s.parked) > 0 {
				if steps++; steps > maxSteps {
					t.Fatalf("sched: still scheduling after %d steps; a goroutine yields without making progress\nschedule: %s",
						maxSteps, s.String())
				}
				s.release(0)
			}
			return
		}
		s.release(x.path[len(x.path)-1].pick)
	}
}

func (p *point) matches(parked []parked) bool {
	if len(p.enabled) != len(parked) {
		return false
	}
	for i, a := range p.enabled {
		if a.id != parked[i].id || a.op != parked[i].op {
			return false
		}
	}
	return true
}

// extend discovers backtracking points even when every enabled transition
// is asleep. A later operation can race with an earlier worker although
// the intervening operations of its own worker were independent.
func (x *search) extend(parked []parked) bool {
	p := point{enabled: make([]alternative, len(parked)), pick: -1}
	if n := len(x.path); n > 0 {
		prev := &x.path[n-1]
		p.fork = prev.fork
		if len(prev.enabled) > 1 {
			p.fork = n
		}
	}
	for i, w := range parked {
		a := &p.enabled[i]
		a.id, a.op = w.id, w.op
		if x.dependent == nil {
			a.backtrack = true
		} else {
			x.conflicts(a, p.fork)
		}
		if p.pick < 0 && !a.sleep {
			p.pick = i
			a.backtrack = true
		}
	}
	if p.pick < 0 {
		return false
	}
	x.path = append(x.path, p)
	return true
}

// conflicts compares a pending operation with earlier releases. Only
// prefixes with two or more choices can supply a backtracking point.
func (x *search) conflicts(a *alternative, fork int) {
	for fork > 0 {
		p := &x.path[fork-1]
		chosen := p.enabled[p.pick]
		if chosen.id != a.id {
			dep := x.dependent(chosen.op, a.op)
			if dep {
				p.backtrack(a.id)
			}
			if fork == len(x.path) {
				if old := p.worker(a.id); old != nil {
					// This worker stayed parked. Earlier conflicts were
					// checked before the release. Wake it only on a conflict.
					a.sleep = old.sleep && !dep
					return
				}
			}
		}
		fork = p.fork
	}
}

func (p *point) worker(id int) *alternative {
	i, ok := slices.BinarySearchFunc(p.enabled, id, func(a alternative, id int) int {
		return cmp.Compare(a.id, id)
	})
	if !ok {
		return nil
	}
	return &p.enabled[i]
}

// backtrack asks for id to run before the chosen operation. If id was
// spawned later, try all awake alternatives, since one of them may lead
// to the conflict. A sleeping worker has already been explored from
// this point, so it needs nothing more.
func (p *point) backtrack(id int) {
	a := p.worker(id)
	if a != nil {
		if !a.sleep {
			a.backtrack = true
		}
		return
	}
	for i := range p.enabled {
		p.enabled[i].backtrack = true
	}
}

// next backs up to the deepest prefix with an unexplored alternative.
// A completed sibling goes to sleep until a dependent operation wakes it.
func (x *search) next() bool {
	for len(x.path) > 0 {
		p := &x.path[len(x.path)-1]
		p.enabled[p.pick].sleep = true
		for i, a := range p.enabled {
			if a.backtrack && !a.sleep {
				p.pick = i
				return true
			}
		}
		*p = point{}
		x.path = x.path[:len(x.path)-1]
	}
	return false
}
