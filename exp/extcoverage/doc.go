/*
Package extcoverage feeds coverage from code the Go compiler did not
instrument — a C library, a subprocess, a kernel emulator — to the
native fuzzing engine of go test -fuzz, on a released toolchain, with
no overlay and no cgo. It is experimental and may change or be removed.

The engine's only coverage signal is the array of 8-bit counters the
compiler places at the start of every Go block. Foreign code has
counters of its own, such as clang's -fsanitize-coverage, but the
engine cannot see them. A [Table] bridges the two: it is a generated
Go switch with one case per foreign counter, and [Table.Mark] runs the
case for every counter the foreign code hit. Each case is a Go block
with its own Go counter, so a foreign edge becomes a Go edge, and an
input that reaches new foreign code is new coverage to the engine,
which then keeps, mutates and minimizes it like any other.

Hit counts survive the bridge. The engine rounds each counter down to
a power of two, so a foreign count of 5 and one of 7 are the same
signal and one of 8 is a new one; Mark runs a counter's case that
many times, so the engine draws the same distinctions on the Go side.

# Generating a table

The switch must be sized to the foreign build and compiled into the
test binary, so it is generated, by covgen:

	//go:generate go run github.com/tmc/fuzztape/exp/cmd/covgen -n 4096 -digest-file libtarget.a targetCoverage

Pass -tags to emit a //go:build constraint on the generated file.

A table carries the [Layout] it expects: its counter count and a digest
of the foreign build. [Table.Mark] refuses counters whose layout differs
from the table's: a table indexes counters by position, so counters from
a different build would mark edges that did not run.

For targets compiled at test time whose digest or exact counter count is
not known until runtime, omit -digest when running covgen (sizing -n to
the maximum counter capacity) and bind the generated table at runtime
with [Table.WithLayout]:

	//go:generate go run github.com/tmc/fuzztape/exp/cmd/covgen -n 4608 -tags linux kernelCoverage

	tab, err := kernelCoverage.WithLayout(worker.Layout())

# Feeding the engine

The fuzzing engine snapshots its counters as soon as the fuzz function
returns — before any [testing.T.Cleanup] runs. Calling [Table.Mark] from
testing.T.Cleanup silently drops the coverage signal.

Call [Table.Mark] inside the fuzz function itself or, in a
[fuzztape.Machine], in an op, Check or [fuzztape.T.Cleanup] (which runs
before the input's sequence returns):

	f.Fuzz(func(t *testing.T, data []byte) {
		counters := runForeign(data)
		if err := targetCoverage.Mark(layout, counters); err != nil {
			t.Fatal(err)
		}
	})

Outside go test -fuzz the counters are not instrumented and Mark only
costs time.

# Comparing at a budget

To compare a fed run with one that is not fed at a budget in
executions (-fuzztime=Nx), turn minimization off with
-fuzzminimizetime=0. go test counts the calls it makes minimizing each
new input against N, so a run that finds more coverage spends more of
its budget minimizing and has less left to search with.
*/
package extcoverage
