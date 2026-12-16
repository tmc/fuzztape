package racesched_test

import (
	"sync"
	"sync/atomic"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/exp/racesched"
)

// lazy is lazy initialization checked without a lock: the flag is
// atomic, but two callers can both find it clear and both write cfg.
// Only the schedules that interleave the check and the write race, and
// every schedule ends with cfg == 42, so no invariant can see it.
type lazy struct {
	s    *racesched.Scheduler
	done atomic.Bool
	cfg  int
}

func (l *lazy) get() int {
	if !l.done.Load() {
		l.s.Yield()
		l.cfg = 42
		l.done.Store(true)
	}
	return l.cfg
}

func lazyMachine() fuzztape.Machine[*lazy] {
	return racesched.Wrap(fuzztape.Machine[*lazy]{
		Init: func(t *fuzztape.T) *lazy {
			return &lazy{s: racesched.New(t)}
		},
		Ops: []fuzztape.Op[*lazy]{
			{Name: "get", Apply: func(_ *fuzztape.T, l *lazy) { l.s.Go("get", func() { l.get() }) }},
			racesched.StepOp("step", func(l *lazy) *racesched.Scheduler { return l.s }),
		},
		// Check reads what the scheduled goroutines write, from the op
		// goroutine. That access must not be reported.
		Check: func(t *fuzztape.T, l *lazy) {
			if l.cfg != 0 && l.cfg != 42 {
				t.Fatalf("cfg = %d", l.cfg)
			}
		},
	})
}

// safe exercises each kind of synchronization a race-free program
// uses between scheduled goroutines: a racesched.Mutex held across a
// Yield, a sync.Mutex that is not, an atomic flag publishing a plain
// write, and a channel passing a pointer.
type safe struct {
	s *racesched.Scheduler

	mu      *racesched.Mutex
	locked  int // guarded by mu
	lockInc int // op goroutine only

	smu     sync.Mutex
	syncd   int // guarded by smu
	syncInc int // op goroutine only

	data  int // published by ready
	ready atomic.Bool

	ch       chan *item
	sent     int // op goroutine only
	received atomic.Int32
}

type item struct{ v int }

func safeMachine() fuzztape.Machine[*safe] {
	get := func(c *safe) *racesched.Scheduler { return c.s }
	return racesched.Wrap(fuzztape.Machine[*safe]{
		Init: func(t *fuzztape.T) *safe {
			c := &safe{ch: make(chan *item, 128)}
			// Registered before New, so it runs after the drain.
			t.Cleanup(func() {
				if c.locked != c.lockInc || c.syncd != c.syncInc {
					t.Errorf("lost update: locked %d of %d, sync %d of %d", c.locked, c.lockInc, c.syncd, c.syncInc)
				}
			})
			c.s = racesched.New(t)
			c.mu = racesched.NewMutex(c.s)
			return c
		},
		Ops: []fuzztape.Op[*safe]{
			{Name: "lockedInc", Apply: func(_ *fuzztape.T, c *safe) {
				c.lockInc++
				c.s.Go("lockedInc", func() {
					c.mu.Lock()
					v := c.locked
					c.s.Yield()
					c.locked = v + 1
					c.mu.Unlock()
				})
			}},
			{Name: "syncInc", Apply: func(_ *fuzztape.T, c *safe) {
				c.syncInc++
				c.s.Go("syncInc", func() {
					c.s.Yield()
					c.smu.Lock()
					c.syncd++
					c.smu.Unlock()
				})
			}},
			{Name: "publish", Apply: func(_ *fuzztape.T, c *safe) {
				c.s.Go("publish", func() {
					if !c.ready.Load() {
						c.data = 7
						c.ready.Store(true)
					}
				})
			}},
			{Name: "read", Apply: func(_ *fuzztape.T, c *safe) {
				c.s.Go("read", func() {
					c.s.Yield()
					if c.ready.Load() && c.data != 7 {
						panic("published data not visible")
					}
				})
			}},
			{Name: "send", Apply: func(_ *fuzztape.T, c *safe) {
				c.sent++
				c.s.Go("send", func() {
					p := &item{v: 1}
					c.s.Yield()
					c.ch <- p
				})
			}},
			{Name: "recv", Apply: func(_ *fuzztape.T, c *safe) {
				c.s.Go("recv", func() {
					c.s.Yield()
					select {
					case p := <-c.ch:
						p.v++
						c.received.Add(1)
					default:
					}
				})
			}},
			racesched.StepOp("step", get),
			racesched.SettleOp("settle", get),
		},
		// Check reads, from the op goroutine, state the scheduled
		// goroutines write. Those accesses must not be reported.
		Check: func(t *fuzztape.T, c *safe) {
			if c.locked > c.lockInc || c.syncd > c.syncInc || int(c.received.Load()) > c.sent {
				t.Fatalf("counts beyond what was started: %d/%d %d/%d %d/%d",
					c.locked, c.lockInc, c.syncd, c.syncInc, c.received.Load(), c.sent)
			}
			if c.ready.Load() && c.data != 7 {
				t.Fatalf("data = %d after publish", c.data)
			}
		},
	})
}

// handoff races on x with no synchronization at all. In the schedule
// "first second second" the race is one the scheduler's own hand-off
// would hide: first writes x and parks, second parks at its Yield
// after that, then writes x.
type handoff struct {
	s *racesched.Scheduler
	x int
}

func handoffMachine(order *string) fuzztape.Machine[*handoff] {
	return racesched.Wrap(fuzztape.Machine[*handoff]{
		Init: func(t *fuzztape.T) *handoff {
			h := &handoff{}
			t.Cleanup(func() { *order = h.s.String() })
			h.s = racesched.New(t)
			h.s.Go("first", func() {
				h.x = 1
				h.s.Yield()
			})
			h.s.Go("second", func() {
				h.s.Yield()
				h.x = 2
			})
			return h
		},
		Ops: []fuzztape.Op[*handoff]{
			racesched.StepOp("step", func(h *handoff) *racesched.Scheduler { return h.s }),
		},
	})
}

// drain races on x with no synchronization. Without a step op every
// writer runs in the drain after the last op, and that is where the
// race is first seen.
type drain struct {
	s *racesched.Scheduler
	x int
}

func (d *drain) inc() { d.x++ }

// drainMachine returns the drain program, with a step op if step is
// set.
func drainMachine(step bool) fuzztape.Machine[*drain] {
	m := fuzztape.Machine[*drain]{
		Init: func(t *fuzztape.T) *drain {
			return &drain{s: racesched.New(t)}
		},
		Ops: []fuzztape.Op[*drain]{
			{Name: "write", Apply: func(_ *fuzztape.T, d *drain) { d.s.Go("write", d.inc) }},
		},
	}
	if step {
		m.Ops = append(m.Ops, racesched.StepOp("step", func(d *drain) *racesched.Scheduler { return d.s }))
	}
	return racesched.Wrap(m)
}

// nested races on x with no synchronization: one op starts two
// goroutines that write x. With nested set, each writer also starts a
// goroutine next to its write, so a nested Go call falls between the
// two writes.
type nested struct {
	s      *racesched.Scheduler
	nested bool
	x      int
}

func (n *nested) first() {
	n.x = 1
	if n.nested {
		n.s.Go("idle", func() {})
	}
}

func (n *nested) second() {
	if n.nested {
		n.s.Go("idle", func() {})
	}
	n.x = 2
}

func nestedMachine(withNested bool) fuzztape.Machine[*nested] {
	return racesched.Wrap(fuzztape.Machine[*nested]{
		Init: func(t *fuzztape.T) *nested {
			return &nested{s: racesched.New(t), nested: withNested}
		},
		Ops: []fuzztape.Op[*nested]{
			{Name: "spawn", Apply: func(_ *fuzztape.T, n *nested) {
				n.s.Go("first", n.first)
				n.s.Go("second", n.second)
			}},
		},
		MaxOps: 1,
	})
}

// plainMachine is an ordinary machine, with no Scheduler, whose op
// writes a word that a goroutine it starts also writes.
func plainMachine() fuzztape.Machine[*int] {
	return fuzztape.Machine[*int]{
		Init: func(*fuzztape.T) *int { return new(int) },
		Ops: []fuzztape.Op[*int]{{Name: "race", Apply: func(_ *fuzztape.T, x *int) {
			done := make(chan struct{})
			go func() {
				*x = 1
				close(done)
			}()
			*x = 2
			<-done
		}}},
	}
}
