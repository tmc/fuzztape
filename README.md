# fuzztape

[![Go Reference](https://pkg.go.dev/badge/github.com/tmc/fuzztape.svg)](https://pkg.go.dev/github.com/tmc/fuzztape)

Typed and stateful testing over `go test -fuzz`.

The fuzzing engine built into `go test` mutates and minimizes flat byte
slices. Fuzztape layers structure on top of those bytes without hiding
them from the engine, so coverage guidance, corpus files, and input
minimization keep working while tests operate on typed values and
operation sequences.

```go
import "github.com/tmc/fuzztape"
```

No dependencies outside the standard library.

## Tapes

A `Tape` reads a fuzz input as a sequence of typed decisions: bytes,
booleans, integers, and choices. Reads past the end of the input return
zero values, so every input decodes to a valid value and shorter inputs
decode to simpler ones. Consumption is strictly front-to-back, which
lets the engine's byte-level minimizer shrink decoded values and
operation sequences without knowing they exist.

```go
func FuzzRoundTrip(f *testing.F) {
	f.Fuzz(func(t *testing.T, data []byte) {
		tape := fuzztape.New(data)
		key := fuzztape.StringUTF8(64)(tape)
		val := fuzztape.Int64()(tape)
		checkRoundTrip(t, key, val)
	})
}
```

## Machines

A `Machine` runs a stateful property test: each fuzz input decodes to a
bounded sequence of operations applied to a fresh system under test,
with an invariant checked after every step.

```go
var m = fuzztape.Machine[*Stack]{
	Init: func(t *fuzztape.T) *Stack { return new(Stack) },
	Ops: []fuzztape.Op[*Stack]{
		{Name: "push", Apply: func(t *fuzztape.T, s *Stack) {
			s.Push(t.Byte())
		}},
		{Name: "pop", When: func(s *Stack) bool { return s.Len() > 0 },
			Apply: func(t *fuzztape.T, s *Stack) {
				s.Pop()
			}},
	},
	Check: func(t *fuzztape.T, s *Stack) {
		if s.Len() < 0 {
			t.Fatalf("negative length %d", s.Len())
		}
	},
	Name: "FuzzStack",
}

func FuzzStack(f *testing.F) { m.Fuzz(f) }
func TestStack(t *testing.T) { m.Run(t, 500) }
```

Both entry points share one corpus: a failure found by `Run` is shrunk
and saved as a seed input, and `Run` replays the saved corpus before its
random cases, so a bug found either way is checked by both. Setting
`Machine.Bubble` runs each case inside a `testing/synctest` bubble,
which makes every case a goroutine-leak check as well. To run one input
with the same bubble setting, call `r := m.ExecTest(t, data)` and check
`r.Failure`. The result gives whole-operation boundaries in `r.Splits`.

Set `Machine.OnExec` to observe each input executed by `Run`, `Fuzz` or
`Replay`, including shrink attempts by `Run`. Copy any input you keep.
`Exec`, `ExecTest` and `Shrink` do not call the hook. `Record.State` gives
the state after each op during seed and token replay and in the result
prepared for `Machine.OnFailure`. It is empty during search and shrinking
and in results from `Exec` and `ExecTest`.

When a case fails, `Run` replays it to confirm the failure, shrinks it
by editing the choices it decoded to (op selections, integers, lengths,
bytes), and saves the result under `testdata/fuzz/<Name>`; with `Name`
unset it saves under a directory named for the test, such as
`testdata/fuzz/TestStack`. When every case passes, `Run` checks the
run's health and fails a machine that tested almost nothing: most cases
rejected, most inputs exhausted before the first op, or an op that
never applied. `Machine.Health` sets the thresholds.

Under `go test -short`, a `Run` of more than 50 random cases runs a
fifth of them, but no fewer than 20 or `Health.MinCases`, and still
replays every saved input.

`Run` seeds its cases from the clock and logs the seed with the command
that reruns it:

```
fuzztape: seed 42 (rerun: go test example.com/stack -run '^TestStack$' -fuzztape.seed=42)
```

`-fuzztape.seed=name` derives the seed from the test name instead, so a
CI gate tries the same inputs on every run. `-fuzztape.failures=all`
keeps searching after the first failure and reports each failure of a
different kind. A passing case runs without a subtest of its own, so
`go test -v` stays short; a failing one is reported in a subtest named
for it, such as `TestStack/case0042`, and `-fuzztape.subtests` runs
every case in its own subtest.

A failing `Run` or `Fuzz` also prints a replay token. `-fuzztape.replay=ft1_...`
runs exactly that case again, with no search and no shrinking, and fails
if the case no longer selects the ops it did, as after renaming or
reordering them.
`-fuzztape.shrink=bytes` shrinks with the byte passes alone, for a
machine the default shrinker handles badly. `-fuzztape.report=FILE`
appends a JSON line for each failure `Run` reports, each replay token
it runs and each health check, for tools that would otherwise parse the
log. In a version 1 health record, `counts` holds the case and op totals
and `ops` gives counts for each op in machine order. In a failure record,
`ops` describes the steps of that execution. `Fuzz` writes no records.
To collect reports from several packages, set `FUZZTAPE_REPORT` to an
absolute path and run `go test -count=1 ./...`.
See the [package documentation](doc.go) for the record format.

Ops receive a `*fuzztape.T`: the tape they draw from and the failure
reporting of the test running them. Report a violation with `t.Fatalf`,
abandon an op that turns out not to apply with `t.Rejectf`, and assert
what should hold once the sequence has settled from `t.Cleanup`. Report
a quantity that grows as the system nears a failure, such as a queue
depth, with `t.Target`, and `Run` guides later inputs toward higher values.

## Subpackages

Each addresses one way a stateful test can pass while testing nothing.

- [`budget`](budget) — an allocation ceiling tied to input size, and a
  ledger requiring every acquire to be matched by a release. Catches the
  decoder that allocates a gigabyte without panicking, and the resource
  leak that only wedges thousands of operations later.
- [`corpus`](corpus) — seed loading, and an audit naming the saved
  inputs that no longer decode to a distinct op sequence.
- [`crashfs`](crashfs) — a writable file system for testing crash recovery.
- [`exp`](exp) — experimental packages that may change or disappear.
  [`prop`](exp/prop) checks single-input properties. [`gen`](exp/gen) and
  [`regexgen`](exp/regexgen) generate values. [`steer`](exp/steer) proposes
  inputs during a search. [`extcoverage`](exp/extcoverage) and
  [`covgen`](exp/cmd/covgen) feed foreign coverage to Go fuzzing.
- [`faults`](faults) — tape-driven fault injection: one-shot read and
  write errors, a read cut after a chosen number of bytes, dropped and
  partial writes, and sleeps that advance virtual time, on an
  `io.ReadWriter`. Experimental wrappers add network and file faults.
  A `faults.Point` can fail a chosen call once or keep failing it on retries.
- [`history`](history) — a `Machine.Exec` history written as NDJSON for
  TLA+ trace validation, with an end marker declaring the event count,
  so a truncated trace is rejected instead of validating as a shorter
  run.
- [`linear`](linear) — linearizability checking for overlapping
  operations, where no single answer is the right one and only the
  existence of *some* valid order settles correctness.
- [`model`](model) — comparison against a reference implementation, or
  against a second real one. Catches the wrong answer that leaves a
  plausible state, which no invariant can see.
- [`repro`](repro) — a failing input turned into a test you can paste.
- [`sched`](sched) — goroutine interleaving as a tape decision, so a
  race reproduces exactly from its corpus file and shrinks to the
  shortest schedule that triggers it. `sched.Explore` instead runs a
  fixed workload under every ordering of its dependent operations.
- [`splice`](splice) — new seeds built by crossing corpus inputs at
  operation boundaries, which the byte-level mutator cannot find on its
  own.
- [`stats`](stats) — per-op applied and rejected counts, so a machine
  that has silently stopped exercising an operation says so.
- [`tlaplus`](tlaplus) — a recorded execution checked against a TLA+
  specification, in pure Go. For contracts with a set of correct
  answers, such as what a log may hold after a crash, stated as the
  spec's next-state relation instead of a hand-written search.

Additional experimental packages and test drivers live in
[fuzztape-ext](https://github.com/tmc/fuzztape-ext).

## Command

`go test -fuzz` fuzzes exactly one target, in one package, per
invocation, and refuses a pattern that matches more. The `fuzztape`
command is the loop that runs them all.

```sh
go install github.com/tmc/fuzztape/cmd/fuzztape@latest

fuzztape list             # every target in the module
fuzztape run -time 5m     # each one, in turn, with its own budget
fuzztape matrix           # JSON for a GitHub Actions matrix
fuzztape test ./...       # go test, built for coverage-guided Run
```

`fuzztape test` takes go test's flags and packages and runs go test
with the current module's packages compiled with
`-d=libfuzzer` edge counters, plus an overlay that reports comparisons,
so `Machine.Run` guides its search toward new edges and toward values
the code compares against. Guidance needs Go 1.26 or 1.27; with any
other Go, `fuzztape test` says so and runs go test unguided. Run
go test directly for a build without guidance.

## Requirements

Go 1.26 or later, for `testing/synctest`.

Under Go 1.27 or later the package additionally provides generic
methods — `Tape.Draw`, `Tape.Pick`, `Tape.OneOf`, and `Gen.Map` — for
left-to-right composition. Code that must build under 1.26 calls
generators directly as `g(tape)` and uses the free functions `Pick`,
`OneOf`, and `Map` instead.

Formatting the repository requires a 1.27 or later `gofmt`, which is
the only toolchain that can parse the file those methods live in, tag
or no tag.

## Provenance

Fuzztape was developed inside [go-iroh](https://github.com/tmc/go-iroh)
as `internal/fuzztape` and extracted here with its history. Its first
consumers were that project's QUIC stream flow-control, socket path
watcher, and content-store machines. The subpackages are shaped by the
bugs that project actually hit: a stream-credit leak invisible until the
pool ran dry, a decoder that allocated gigabytes on an 11-byte frame, a
data-loss bug found by differential fuzzing against another
implementation.

## API stability

The API is not yet stable and may change without notice before v1.0.
See [CHANGELOG.md](CHANGELOG.md) for breaking changes between releases.
