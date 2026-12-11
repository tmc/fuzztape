// Package budget bounds the work and the resources an op sequence is
// allowed to consume.
//
// Two failure modes survive an ordinary invariant. A decoder given a
// large length prefix allocates gigabytes without panicking, so a
// no-panic property sleeps straight through the bug. And a system that
// acquires a resource — a stream credit, a connection, a goroutine —
// and fails to return it stays correct-looking for the whole run,
// wedging only once the pool is exhausted, thousands of operations
// after the op that leaked.
//
// [Alloc] catches the first by tying allocation to input size, on the
// principle that a len(input)-byte input justifies only a bounded
// multiple of that in work. [Ledger] catches the second by requiring
// that every acquire is matched by a release before the sequence ends.
// Both are registered from [fuzztape.Machine] Init and report at the
// end of the sequence, which is the only moment at which "the system
// should have settled" is a meaningful claim.
package budget

import (
	"fmt"
	"math"
	"math/bits"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/tmc/fuzztape"
)

// A Ledger records resources an op sequence acquires and releases, so
// that one left outstanding at the end of the sequence is reported as
// the leak it is. The zero Ledger is ready to use. Methods are safe for
// concurrent use, so a system under test may account from its own
// goroutines.
type Ledger struct {
	mu        sync.Mutex
	out       map[string]int
	peak      map[string]int
	unmatched []string
}

// Acquire records one acquisition of the named resource.
func (l *Ledger) Acquire(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.out == nil {
		l.out, l.peak = map[string]int{}, map[string]int{}
	}
	l.out[name]++
	if l.out[name] > l.peak[name] {
		l.peak[name] = l.out[name]
	}
}

// Release records one release of the named resource. A release with no
// matching acquire is itself an error, recorded and reported by
// [Ledger.Check]: double frees and phantom releases are as much a
// bug as a leak, and silently clamping at zero would hide them.
func (l *Ledger) Release(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.out == nil {
		l.out, l.peak = map[string]int{}, map[string]int{}
	}
	if l.out[name] == 0 {
		l.unmatched = append(l.unmatched, name)
		return
	}
	l.out[name]--
}

// Outstanding returns the number of the named resource acquired and not
// yet released.
func (l *Ledger) Outstanding(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out[name]
}

// Peak returns the largest number of the named resource outstanding at
// once, which is what a capacity claim should be checked against.
func (l *Ledger) Peak(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.peak[name]
}

// Check registers a cleanup that runs when the sequence ends and fails
// if any resource is still outstanding or any release went unmatched.
// Call it from [fuzztape.Machine] Init.
//
// Under Machine.Bubble the check runs inside the bubble, before its
// exit check, so a leaked resource and a leaked goroutine are reported
// from the same input rather than one masking the other.
//
// Cleanups run last-in, first-out, so the check runs after every
// cleanup registered after it. Call Check first in Init, before
// registering a cleanup that releases resources at the end of the
// sequence and before [github.com/tmc/fuzztape/sched.New], whose
// cleanup settles goroutines that may still hold them; the releases
// then happen before the ledger is read.
func (l *Ledger) Check(t *fuzztape.T) {
	t.Cleanup(func() {
		leaked, unmatched := l.imbalance()
		if leaked != "" {
			t.Errorf("budget: resources outstanding at end of sequence: %s", leaked)
		}
		if unmatched != "" {
			t.Errorf("budget: released without acquiring: %s", unmatched)
		}
	})
}

// imbalance describes what is left over: resources still outstanding
// and releases that had no matching acquire.
func (l *Ledger) imbalance() (leaked, unmatched string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for name, n := range l.out {
		if n != 0 {
			out = append(out, fmt.Sprintf("%s x%d", name, n))
		}
	}
	slices.Sort(out)
	if len(out) > 0 {
		leaked = strings.Join(out, ", ")
	}
	if len(l.unmatched) > 0 {
		u := slices.Clone(l.unmatched)
		slices.Sort(u)
		unmatched = strings.Join(slices.Compact(u), ", ")
	}
	return leaked, unmatched
}

// Alloc registers a check that runs when the sequence ends and fails if
// it allocated more than perInputByte bytes for every byte of the input,
// plus overhead. Call it from [fuzztape.Machine] Init. A ceiling too
// large for a uint64 is no ceiling: it saturates rather than wrapping.
//
// The measurement is [runtime.MemStats] TotalAlloc, which counts bytes
// ever allocated and never decreases. That choice is what makes the
// check deterministic: a live-heap measurement such as HeapAlloc would
// rise and fall with collection, so the same input could pass or fail
// depending on when the collector ran. A cumulative counter cannot.
//
// Determinism holds across a run and across toolchains, but not across
// build configurations. The counter measures the binary that is
// running, and an instrumented build allocates more: the race
// detector's shadow state is heap like anything else, and the same work
// measured about a fifth higher under -race than without it. So a
// ceiling tuned on an ordinary build can trip under -race. Leave
// headroom for it rather than keeping a second ceiling in step.
//
// The counter is also process-wide, not sequence-wide: it counts every
// goroutine in the binary. Machine cases run one after another, so an
// ordinary run measures only the sequence, but a parallel test in the
// same binary or a background goroutine of the program's own lands in
// the measurement and can trip a ceiling the sequence never approached.
//
// Reading it stops the world, so this costs roughly a microsecond per
// input — negligible for [fuzztape.Machine.Run] and for targeted
// fuzzing, but real at full fuzzing throughput. Enable it while hunting
// the unbounded-allocation class, not in every machine forever.
//
// Allocations Run makes for its own bookkeeping can add a small residual
// to what Alloc measures.
func Alloc(t *fuzztape.T, perInputByte, overhead uint64) {
	max := allocCeiling(perInputByte, overhead, uint64(t.Len()))
	start := totalAlloc()
	t.Cleanup(func() {
		if used := totalAlloc() - start; used > max {
			t.Errorf("budget: %d-byte input allocated %d bytes, over the %d-byte ceiling (%d/byte + %d)",
				t.Len(), used, max, perInputByte, overhead)
		}
	})
}

// allocCeiling returns overhead + perInputByte*n, saturating at
// math.MaxUint64 on overflow.
func allocCeiling(perInputByte, overhead, n uint64) uint64 {
	hi, prod := bits.Mul64(perInputByte, n)
	if hi != 0 {
		return math.MaxUint64
	}
	sum, carry := bits.Add64(overhead, prod, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

// totalAlloc returns the cumulative bytes allocated by this process.
func totalAlloc() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.TotalAlloc
}
