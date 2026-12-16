package racesched

import (
	"context"
	"fmt"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/tmc/fuzztape"
)

// maxSteps bounds [Scheduler.Settle] and New's cleanup, so a goroutine
// that yields forever is reported rather than hanging the run.
const maxSteps = 10000

// stepTimeout bounds how long a released goroutine may run before it
// reaches a scheduling point or returns. One that takes longer is
// almost always blocked on something the scheduler does not control.
// It is a variable only so tests can shorten it.
var stepTimeout = 10 * time.Second

// LabelKey is the [runtime/pprof] goroutine label under which
// [Scheduler.Go] records a goroutine's name and spawn order. It has the
// same value as sched.LabelKey.
const LabelKey = "fuzztape.sched"

// A Scheduler runs registered goroutines one at a time, in an order
// drawn from the tape, and under -race fails the case when two of them
// race. Use [New] to make one; the zero value is not usable.
//
// The fields from mu to changed are shared between the op goroutine and
// the scheduled ones, and are read and written only under mu with the
// race detector's view of mu hidden. The methods that touch them are
// go:norace, and use no runtime helper (append, copy, maps) that
// reports its own accesses, so the bookkeeping is not itself reported.
type Scheduler struct {
	t   *fuzztape.T
	det detector

	mu          sync.Mutex
	parked      *waiter // sorted by id
	pending     int     // started by Go, not yet at its first park
	spawned     int     // total started by Go; the last id handed out
	running     int     // id of the goroutine released most recently
	runningName string
	active      bool          // the released goroutine has not yet stopped
	changed     chan struct{} // signaled when pending or active changes

	order []string // op goroutine only
	stuck bool     // op goroutine only: a release timed out

	// hist is where each scheduled goroutine merges its history when
	// it stops, so the op goroutine can acquire them all once no op is
	// left to start another.
	hist byte
}

// A waiter is a goroutine blocked in the scheduler: parked, so Step
// may release it, or waiting for a [Mutex], so it may not.
type waiter struct {
	id   int
	name string
	ch   chan struct{}
	next *waiter
}

// New returns a Scheduler drawing its decisions from t, and registers
// cleanups that drain the remaining goroutines when the op sequence
// ends and then report any race the drain caused. Call it from
// [fuzztape.Machine] Init. Do not set Machine.Bubble: under -race, New
// fails a case run in a synctest bubble.
//
// New calls [fuzztape.T.OmitState], so replays and failure reports do
// not format the state after each op: fuzztape.Record.State is empty
// and the op log shows no states.
//
// Under -race the test binary must be started by [Main], and the
// machine run through [Wrap]; New fails t otherwise.
//
// Cleanups run last in, first out, so only those registered before New
// run after its drain. One registered later, in Init after New or in an
// op's Apply, runs before the drain and outside Wrap, even if the op
// called [Scheduler.Settle]: its reads of state the scheduled
// goroutines wrote can be reported as races that the program does not
// have. Register such cleanups in Init, before calling New.
func New(t *fuzztape.T) *Scheduler {
	t.OmitState()
	s := &Scheduler{t: t, changed: make(chan struct{}, 1)}
	s.det.start(t)
	// Cleanups run last in, first out: drain, then the final check.
	// After the drain the op goroutine starts no scheduled goroutine,
	// so it may take their history: cleanups registered before New
	// then read their state in order.
	t.Cleanup(func() {
		raceAcquire(unsafe.Pointer(&s.hist))
		s.check(t.Errorf)
	})
	t.Cleanup(s.drain)
	return s
}

// Go starts f as a scheduled goroutine. It begins parked, so the tape
// chooses when it first runs. Call it from an op or from a scheduled
// goroutine.
//
// The go statement is the one scheduler edge the race detector keeps:
// f happens after everything its caller did before calling Go, as it
// would after a plain go statement. Go itself must add no other edge
// the race detector sees: it builds the label without fmt, whose
// sync.Pool of printers would order the caller after whichever
// goroutine last formatted.
func (s *Scheduler) Go(name string, f func()) {
	id := s.spawn()
	label := name + "#" + strconv.Itoa(id)
	go func() {
		pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels(LabelKey, label)))
		raceOff()
		s.park(id, name)
		raceOn()
		defer func() {
			raceReleaseMerge(unsafe.Pointer(&s.hist))
			raceOff()
			s.stop()
			raceOn()
		}()
		f()
	}()
}

// stop records that the running goroutine has returned.
//
//go:norace
func (s *Scheduler) stop() {
	s.mu.Lock()
	s.active = false
	s.notify()
	s.mu.Unlock()
}

// notify wakes the op goroutine if it is waiting in wait. s.mu is held.
//
//go:norace
func (s *Scheduler) notify() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

//go:norace
func (s *Scheduler) spawn() int {
	raceOff()
	defer raceOn()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending++
	s.spawned++
	return s.spawned
}

// Yield offers a scheduling point: the calling goroutine parks, and
// runs again only when the tape selects it. Call it only from a
// goroutine started by [Scheduler.Go]. Called while no scheduled
// goroutine is running, as from an op, Yield fails the case.
//
// The race detector does not see the hand-off. Code after Yield is
// ordered after other goroutines' code only by the program's own
// synchronization, as it would be without a scheduler.
func (s *Scheduler) Yield() {
	raceReleaseMerge(unsafe.Pointer(&s.hist))
	raceOff()
	ok := s.park(0, "")
	raceOn()
	if !ok {
		s.t.Fatalf("racesched: Yield called while no scheduled goroutine is running; call it only from a goroutine started by Go")
	}
}

// park adds the calling goroutine to the parked set and blocks it until
// released. Go passes a new goroutine's id and name; Yield passes zero
// to park the running one, and park reports false without parking if
// none is running. The caller hides it from the race detector.
//
//go:norace
func (s *Scheduler) park(id int, name string) bool {
	w := &waiter{ch: make(chan struct{})}
	s.mu.Lock()
	if id == 0 {
		if !s.active {
			s.mu.Unlock()
			return false
		}
		id, name = s.running, s.runningName
		s.active = false
	} else {
		s.pending--
	}
	w.id, w.name = id, name
	s.insert(w)
	s.notify()
	s.mu.Unlock()
	<-w.ch
	return true
}

// insert adds w to the parked list in id order. s.mu is held.
//
//go:norace
func (s *Scheduler) insert(w *waiter) {
	p := &s.parked
	for *p != nil && (*p).id < w.id {
		p = &(*p).next
	}
	w.next = *p
	*p = w
}

// count returns the number of parked goroutines and, if pending, those
// not yet at their first park.
//
//go:norace
func (s *Scheduler) count(pending bool) int {
	raceOff()
	defer raceOn()
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for w := s.parked; w != nil; w = w.next {
		n++
	}
	if pending {
		n += s.pending
	}
	return n
}

// Step releases one parked goroutine, chosen by the tape, runs it to its
// next scheduling point, and reports whether there was one to release.
// Call it from an op. If the segment it ran raced with another
// scheduled goroutine, Step fails the case with both stacks.
//
// Before choosing, Step waits for goroutines started since the last
// step to reach their first park, so the tape chooses among all of
// them. After releasing one, it waits for that goroutine to park again
// or return, so exactly one runs at a time. A goroutine that does
// neither within ten seconds fails the case.
func (s *Scheduler) Step() bool {
	if s.stuck {
		return false
	}
	err := s.wait()
	n := s.count(false)
	if err != nil {
		s.t.Fatalf("racesched: %v", err)
	}
	if n == 0 {
		return false
	}
	i := s.t.IntN(n)
	raceOff()
	s.release(i)
	raceOn()
	if err := s.wait(); err != nil {
		s.t.Fatalf("racesched: %v", err)
	}
	s.check(s.t.Fatalf)
	return true
}

// wait blocks until no scheduled goroutine is running and every one
// started has reached its first park.
//
// The timer is made where the race detector sees it: the goroutine that
// fires it inherits its creator's history only through that edge, and
// without it reads time's package state racily. The waits themselves
// are hidden. A timeout's error is formatted after the race detector's
// view is restored: fmt's sync.Pool of printers synchronizes in a way
// the race detector must see, or its reuse of a printer last used by a
// scheduled goroutine is reported as a race.
func (s *Scheduler) wait() error {
	if s.stuck {
		return fmt.Errorf("an earlier release timed out")
	}
	timer := time.NewTimer(stepTimeout)
	defer timer.Stop()
	raceOff()
	for !s.idle() {
		select {
		case <-s.changed:
		case <-timer.C:
			s.stuck = true
			label := s.runningLabel()
			raceOn()
			return fmt.Errorf("%s did not reach a scheduling point within %v; it is blocked outside the scheduler (a channel, a sync.Mutex held across Yield, I/O) or not making progress\nschedule: %s",
				label, stepTimeout, s)
		}
	}
	raceOn()
	return nil
}

//go:norace
func (s *Scheduler) idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.active && s.pending == 0
}

// runningLabel names the running goroutine, or the goroutines not yet
// at their first park. It is called with the race detector's view
// hidden, so it does not use fmt.
//
//go:norace
func (s *Scheduler) runningLabel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return strconv.Itoa(s.pending) + " goroutine(s) started by Go"
	}
	return s.runningName + "#" + strconv.Itoa(s.running)
}

// isActive reports whether a scheduled goroutine is running. Called
// from a scheduled goroutine, it reports whether that goroutine is the
// one Step released, as it always is when used as documented.
//
//go:norace
func (s *Scheduler) isActive() bool {
	raceOff()
	defer raceOn()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// release lets the ith parked goroutine run; the caller then waits for
// it to stop. Only the op goroutine calls it, with every scheduled
// goroutine stopped and the race detector's view of its synchronization
// hidden.
//
//go:norace
func (s *Scheduler) release(i int) {
	s.mu.Lock()
	p := &s.parked
	for ; i > 0; i-- {
		p = &(*p).next
	}
	w := *p
	*p = w.next
	s.running, s.runningName = w.id, w.name
	s.active = true
	s.mu.Unlock()
	s.order = append(s.order, w.name)
	close(w.ch)
}

// Settle steps until no goroutine is parked. It gives up and fails the
// test after a large number of steps.
func (s *Scheduler) Settle() {
	for n := 0; ; n++ {
		if n >= maxSteps {
			s.t.Errorf("racesched: still scheduling after %d steps; a goroutine yields without making progress\nschedule: %s",
				maxSteps, s.String())
			return
		}
		if !s.Step() {
			return
		}
	}
}

// drain releases every remaining goroutine in spawn order without
// drawing from the tape.
func (s *Scheduler) drain() {
	if s.stuck {
		return
	}
	for n := 0; ; n++ {
		err := s.wait()
		k := s.count(false)
		switch {
		case err != nil:
			s.t.Errorf("racesched: %v", err)
			return
		case k == 0:
			return
		case n >= maxSteps:
			s.t.Errorf("racesched: still scheduling after %d steps; a goroutine yields without making progress\nschedule: %s",
				maxSteps, s.String())
			return
		}
		raceOff()
		s.release(0)
		raceOn()
		if err := s.wait(); err != nil {
			s.t.Errorf("racesched: %v", err)
			return
		}
	}
}

// Parked returns the number of goroutines waiting to be scheduled,
// counting those started by [Scheduler.Go] that have not yet reached
// their first park. A goroutine waiting for a [Mutex] is not counted.
func (s *Scheduler) Parked() int {
	return s.count(true)
}

// Order returns the names of the goroutines released so far, in order.
// Call it from the op goroutine.
func (s *Scheduler) Order() []string {
	return append([]string(nil), s.order...)
}

// String returns the schedule as a single line.
func (s *Scheduler) String() string {
	return strings.Join(s.order, " ")
}

// Wrap returns a copy of m that calls m's Init, Check, and each op's
// When and Apply through this package. Under -race, the race detector
// configuration that [Main] installs ignores races with accesses made
// while one of those calls is on the stack. Other machines and tests
// in the binary are checked as usual. Run every machine that calls
// [New] through Wrap; under -race, New fails the case otherwise.
//
// The suppression follows the call stack, not the machine. It covers
// whatever those calls run synchronously, including another machine
// executed from an op, whose races then go unreported. It does not
// cover goroutines they start; but a scheduled goroutine that itself
// runs a wrapped machine's callbacks has its accesses there ignored,
// and its races with other scheduled goroutines can go unreported.
// Wrap only the machine that calls New, and do not run a wrapped
// machine, or its callbacks, as scheduled work.
func Wrap[S any](m fuzztape.Machine[S]) fuzztape.Machine[S] {
	if init := m.Init; init != nil {
		m.Init = func(t *fuzztape.T) (s S) {
			opSide(func() { s = init(t) })
			return s
		}
	}
	if check := m.Check; check != nil {
		m.Check = func(t *fuzztape.T, s S) {
			opSide(func() { check(t, s) })
		}
	}
	ops := make([]fuzztape.Op[S], len(m.Ops))
	for i, op := range m.Ops {
		if when := op.When; when != nil {
			op.When = func(s S) (ok bool) {
				opSide(func() { ok = when(s) })
				return ok
			}
		}
		if apply := op.Apply; apply != nil {
			op.Apply = func(t *fuzztape.T, s S) {
				opSide(func() { apply(t, s) })
			}
		}
		ops[i] = op
	}
	m.Ops = ops
	return m
}

// opSide calls f. Under -race, the race detector ignores every race with
// an access whose stack has an opSide frame: see suppressions.
//
//go:noinline
func opSide(f func()) { f() }

// StepOp returns an op that releases one parked goroutine.
func StepOp[S any](name string, get func(S) *Scheduler) fuzztape.Op[S] {
	return fuzztape.Op[S]{
		Name:  name,
		When:  func(s S) bool { return get(s).Parked() > 0 },
		Apply: func(t *fuzztape.T, s S) { get(s).Step() },
	}
}

// SettleOp returns an op that runs the schedule to quiescence.
func SettleOp[S any](name string, get func(S) *Scheduler) fuzztape.Op[S] {
	return fuzztape.Op[S]{
		Name:  name,
		When:  func(s S) bool { return get(s).Parked() > 0 },
		Apply: func(t *fuzztape.T, s S) { get(s).Settle() },
	}
}

// A Mutex is a mutual exclusion lock whose waiters park in a
// [Scheduler] instead of blocking, so a goroutine may hold it across
// [Scheduler.Yield]. A [sync.Mutex] held across a Yield would leave its
// waiter blocked outside the scheduler, and the step that released it
// would time out.
//
// Lock and Unlock must be called from goroutines started by
// [Scheduler.Go]; called from an op, they fail the case. A contended
// Lock parks the caller until Unlock hands it the lock; it then waits
// to be released by Step like any parked goroutine. Use [NewMutex] to
// make one.
//
// The hand-off goes through the scheduler, which the race detector
// does not see, so Unlock and Lock add the edge back themselves: what a
// goroutine did before Unlock happens before what the next holder does
// after Lock.
type Mutex struct {
	s       *Scheduler
	locked  bool
	waiters *waiter // FIFO
}

// NewMutex returns an unlocked Mutex scheduled by s.
func NewMutex(s *Scheduler) *Mutex {
	return &Mutex{s: s}
}

// Lock locks m, parking the caller while another goroutine holds it.
// Called while no scheduled goroutine is running, as from an op, Lock
// fails the case, whether or not m is held. Held, nothing could
// release the caller; free, the caller would take the history of m's
// last holder, and every goroutine it later started would be ordered
// after that holder, hiding their races.
func (m *Mutex) Lock() {
	if !m.s.isActive() {
		m.s.t.Fatalf("racesched: Mutex.Lock called while no scheduled goroutine is running; lock it only from a goroutine started by Go")
	}
	raceReleaseMerge(unsafe.Pointer(&m.s.hist))
	raceOff()
	if w := m.enqueue(); w != nil {
		<-w.ch
	}
	raceOn()
	raceAcquire(unsafe.Pointer(m))
}

// enqueue takes m if it is free and returns nil, or queues the running
// goroutine as a waiter and returns it.
//
//go:norace
func (m *Mutex) enqueue() *waiter {
	s := m.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !m.locked {
		m.locked = true
		return nil
	}
	w := &waiter{id: s.running, name: s.runningName, ch: make(chan struct{})}
	p := &m.waiters
	for *p != nil {
		p = &(*p).next
	}
	*p = w
	s.active = false
	s.notify()
	return w
}

// Unlock unlocks m. If a goroutine is waiting, m passes to it, and it
// becomes parked: it runs when Step next selects it. Unlock is not a
// scheduling point. Called while no scheduled goroutine is running, as
// from an op, Unlock fails the case.
func (m *Mutex) Unlock() {
	if !m.s.isActive() {
		m.s.t.Fatalf("racesched: Mutex.Unlock called while no scheduled goroutine is running; unlock it only from a goroutine started by Go")
	}
	raceRelease(unsafe.Pointer(m))
	raceOff()
	ok := m.handoff()
	raceOn()
	if !ok {
		panic("racesched: unlock of unlocked Mutex")
	}
}

//go:norace
func (m *Mutex) handoff() bool {
	s := m.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if !m.locked {
		return false
	}
	w := m.waiters
	if w == nil {
		m.locked = false
		return true
	}
	m.waiters = w.next
	w.next = nil
	s.insert(w)
	return true
}
