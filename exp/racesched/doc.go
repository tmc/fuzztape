// Package racesched is a variant of fuzztape's sched package whose
// Scheduler lets the race detector see races between the goroutines it
// schedules. It is experimental and may change or be removed.
//
// Under sched, a race between two scheduled goroutines goes unreported:
// every hand-off between them passes through a channel and a mutex, so
// the race detector sees a fully ordered program. Under -race, this
// Scheduler hides its own synchronization from the race detector
// (runtime.RaceDisable), so the goroutines it runs are ordered only by
// the program's own synchronization, as they would be without it. A
// race found under a schedule fails the case with both stacks; the
// case then shrinks, and replays from its token.
//
// Use it as sched, without Machine.Bubble, run the machine through
// [Wrap], and start the test binary with [Main]:
//
//	func TestMain(m *testing.M) { os.Exit(racesched.Main(m)) }
//
// New turns off fuzztape's state snapshot for the case
// ([fuzztape.T.OmitState]): replaying a token or a saved failing input
// would otherwise format the state with %v after each op, and that
// read could hide the race being replayed. The op log of a failure
// lists the ops without states.
//
// Without -race, the Scheduler schedules as sched does and detects
// nothing; Main just runs the tests.
//
// # How it works
//
//   - The op goroutine never acquires a scheduled goroutine's history,
//     and no scheduled goroutine acquires another's through the
//     scheduler. Edges come only from the program's go statements,
//     channels, sync and sync/atomic, which the race detector sees as
//     usual, and from [Mutex], whose hand-off goes through the scheduler
//     and which adds its edge back with runtime.RaceRelease and
//     runtime.RaceAcquire.
//   - An op or Check reading state a scheduled goroutine wrote is
//     therefore unordered with that write. Under the scheduler the two
//     never run at once, so Main configures the race detector to
//     suppress every report with an access made under [Wrap]: the
//     machine's Init, Check, and ops' When and Apply. Other machines and
//     tests in the binary are checked as usual, unless run from inside
//     one of those calls (see Limits).
//   - Once New's cleanup has drained the scheduled goroutines, the op
//     goroutine acquires their history, so cleanups registered before
//     New, and code after Machine.Exec returns, read their state in
//     order.
//   - Main also sends reports to a log file, which the Scheduler reads
//     after each step, and sets suppress_equal_stacks=0, so a race found
//     again while shrinking or replaying is reported again.
//
// The technique follows go-dst-kit's race detection under simulation
// (github.com/prince776/go-dst-kit).
//
// # Limits
//
//   - Only races between two scheduled goroutines are reported. A race
//     between an op or Check and a scheduled goroutine is suppressed by
//     design, even if the op's code is the system under test, and so is
//     one between an op and a goroutine it starts with a go statement.
//     Read state the scheduled goroutines wrote from an op, Check or a
//     cleanup registered in Init before New. A cleanup registered after
//     New, in Init or in an op's Apply, runs before the drain, outside
//     Wrap, even if the op called Settle, and its read is reported.
//   - Suppression follows the call stack, not the machine. It covers
//     whatever Init, Check, When and Apply run synchronously, including
//     another machine executed from an op, whose races then go
//     unreported. It does not cover goroutines an op starts, but a
//     scheduled goroutine that itself runs a wrapped machine's callbacks
//     has its accesses there suppressed, and its races with other
//     scheduled goroutines can go unreported. Wrap only the machine that
//     calls New, and do not run a wrapped machine as scheduled work.
//   - Scheduled goroutines run one at a time, handed a baton, not in a
//     synctest bubble: a race inside a bubble ends the whole test, so it
//     could not be shrunk. There is no virtual time and no leak check. A
//     scheduled goroutine must stop only at a scheduling point (Yield, a
//     contended Mutex) or by returning; one blocked on anything else — a
//     channel no one is ready on, a sync.Mutex held across a Yield, I/O
//     — fails the case after ten seconds. The case then shrinks like
//     any other, and each attempt that reaches the blocked goroutine
//     waits the full ten seconds and leaves it blocked, so one such
//     program can take minutes.
//   - Yield, Mutex.Lock and Mutex.Unlock called while no scheduled
//     goroutine runs, as from an op, fail the case.
//   - Goroutines deadlocked on Mutex are not reported: they are not
//     parked, so Step and the drain find nothing to release, and the
//     case passes with them still blocked.
//   - A race is attributed to the case running when the race detector
//     reports it. Races from goroutines outside the scheduler, such as
//     those of a parallel test, fail whichever case is running.
//   - An op or Check that reads a word the scheduled goroutines write
//     races with them, and that race is suppressed. After it, a race
//     between two scheduled goroutines on the same word can go
//     unreported for the rest of the case. This is common,
//     not a corner case: over 400 random inputs, a Check that read the
//     racy word missed 50 of 234 racy cases in one program and 102 of
//     207 in another. Read such state in a cleanup registered before
//     New, which runs after the final check, rather than in Check.
//   - Each race fails the test as well as the case: the testing package
//     fails any test during which the race detector reports.
//   - A test binary not started by Main, or a machine not run through
//     Wrap, fails every case under -race. That failure is shrunk and
//     saved under testdata/fuzz like a found bug; delete the file once
//     Main and Wrap are in place.
//   - Explore and YieldAt from sched are not provided.
package racesched
