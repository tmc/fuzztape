package extcoverage

import (
	"fmt"
)

// A Layout identifies an array of foreign coverage counters.
type Layout struct {
	// Counters is the number of 8-bit counters in the array.
	Counters int

	// Digest identifies the foreign build the counters come from,
	// such as "sha256:" followed by the hex digest of the
	// instrumented library. Two builds with the same digest must
	// assign the same edge to each counter index.
	Digest string
}

// String returns a description of l for error messages.
func (l Layout) String() string {
	return fmt.Sprintf("%d counters, digest %q", l.Counters, l.Digest)
}

// A Table replays foreign counters as Go coverage. It is created by
// code that covgen generates; see the package documentation.
type Table struct {
	cap    int
	layout Layout
	mark   func(i int)
}

// NewTable returns a Table for l whose mark function runs the Go block
// standing for counter i. It is called by generated code: mark is only
// useful if each counter's block is distinct Go code compiled with
// fuzzing instrumentation.
func NewTable(l Layout, mark func(i int)) *Table {
	if l.Counters < 0 {
		panic("extcoverage: negative counter count")
	}
	return &Table{cap: l.Counters, layout: l, mark: mark}
}

// Layout returns the layout the table expects in [Table.Mark].
func (t *Table) Layout() Layout { return t.layout }

// WithLayout returns a view of t bound to runtime layout l, sharing t's
// generated counter blocks. It is for targets compiled at test time
// whose digest or counter count is not known when covgen runs.
//
// l.Counters must be in [0, capacity], where capacity is the counter
// count t was originally generated with.
func (t *Table) WithLayout(l Layout) (*Table, error) {
	if l.Counters < 0 || l.Counters > t.cap {
		return nil, fmt.Errorf("extcoverage: layout has %d counters, table capacity is %d", l.Counters, t.cap)
	}
	return &Table{cap: t.cap, layout: l, mark: t.mark}, nil
}

// Mark validates l against the table's layout and replays counters as
// Go coverage. For each nonzero count it runs that counter's block as
// many times as the largest power of two not above the count, which is
// the bucket the fuzzing engine reduces a Go count to.
//
// Mark returns an error, having marked nothing, if l differs from the
// table's layout or len(counters) != l.Counters. Counters should be
// reset by the caller between inputs, and wrapped counts should skip
// zero so a hit edge never reads as unhit.
//
// Mark must run before the fuzz function returns (in a Machine, inside
// an op, Check, or [fuzztape.T.Cleanup] — never [testing.T.Cleanup]).
func (t *Table) Mark(l Layout, counters []byte) error {
	if l != t.layout {
		return fmt.Errorf("extcoverage: got layout %v, table has %v", l, t.layout)
	}
	if len(counters) != t.layout.Counters {
		return fmt.Errorf("extcoverage: got %d counters, table has %d", len(counters), t.layout.Counters)
	}
	for i, c := range counters {
		for range bucket[c] {
			t.mark(i)
		}
	}
	return nil
}

// bucket maps a count to the largest power of two not above it, the
// rounding internal/fuzz applies to Go's counters before comparing
// coverage.
var bucket [256]byte

func init() {
	for i := range bucket {
		b := byte(i)
		b |= b >> 1
		b |= b >> 2
		b |= b >> 4
		bucket[i] = b - b>>1
	}
}
