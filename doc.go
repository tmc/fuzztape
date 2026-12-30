/*
Package fuzztape adapts go test -fuzz for typed and stateful testing.

The fuzzing engine built into go test mutates and minimizes flat byte
slices. Fuzztape layers structure on top of those bytes without hiding
them from the engine, so coverage guidance, corpus files, and input
minimization keep working while tests operate on typed values and
operation sequences.

# Tapes

A [Tape] reads a fuzz input as a sequence of typed decisions: bytes,
booleans, integers, and choices. Reads past the end of the input return
zero values, so every input decodes to a valid value and shorter inputs
decode to simpler ones. Consumption is strictly front-to-back, which
lets the engine's byte-level minimizer shrink decoded values and
operation sequences without knowing they exist: truncating an input
truncates the decoded behavior.

[Tape.IntN] deliberately skews toward boundary values — 0, 1, n-1, and
powers of two — because most bugs live at boundaries and uniform random
bytes rarely land there. [Float64] and [StringUTF8] skew the same way,
toward NaN and the infinities, toward the UTF-8 encoding boundaries,
and [Int64] and its fixed-width siblings toward MinInt, -1, the bit
width, and powers of two.

# Generators

A [Gen] composes typed generators over a Tape. Generators are plain
functions, combined with [Const], [IntRange], [OneOf], [Map], [Weighted],
and [SliceOf]; every generator bottoms out in Tape reads, so the tape's
decoding and shrinking properties hold for generated values
automatically.

# Machines

A [Machine] runs a stateful property test: each fuzz input decodes to a
bounded sequence of operations applied to a fresh system under test,
with an invariant checked after every step. A machine runs either under
go test -fuzz ([Machine.Fuzz]) or as a bounded number of pseudo-random
cases inside an ordinary test ([Machine.Run]), sharing one corpus: a
failure found by either is shrunk, saved as a seed input, and replayed
by both. A panic out of an op counts as a failure and takes that same
path, so the crash a fuzz target most often finds arrives as a minimal
op sequence rather than as a raw traceback.

A typical machine and its two entry points:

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

	func FuzzStack(f *testing.F)  { m.Fuzz(f) }
	func TestStack(t *testing.T)  { m.Run(t, 500) }

After its random cases pass, [Machine.Run] checks the run's health and
fails a machine that passed by testing almost nothing: one where most
cases applied no op, where most inputs ran out before the first op
decoded, or where some op never applied at all. It stops a run early
once the rejected or overrun ratio has clearly failed. [Machine.Health]
sets the thresholds and opts out of each check.

When a case fails, [Machine.Run] replays it to confirm that it fails,
shrinks it by editing the choices it decoded to (op selections,
integers, lengths, bytes), and saves the smallest input that still fails
the same way. An input that does not fail again is saved unshrunk.
-fuzztape.shrink=bytes shrinks with the byte-level passes alone, an
escape hatch for a machine the choice shrinker handles badly. With
[Machine.Name] unset, Run saves under a directory named for the test.

Under go test -short, when asked for more than 50 random cases,
[Machine.Run] runs a fifth of them (at least 20, or [Health.MinCases]
if higher) and still replays every saved input.

[Machine.Run] seeds its random cases from the clock, so repeated runs
try new inputs, and logs the seed with the go test command that reruns
it. Three flags change that:

  - -fuzztape.seed=N pins the seed; -fuzztape.seed=name derives it from
    the test's name, for a gate that tries the same inputs every run.
  - -fuzztape.failures=all keeps searching after the first failure and
    reports each failure of a different kind, where Run otherwise stops
    at the first.
  - -fuzztape.replay=ft1_... runs only the case in a replay token, which
    a failing Run or Fuzz prints: no search, no shrinking, no corpus
    writes. The token records the ops the case selected, and the replay
    fails if the input now selects different ones, as it can after the
    ops are renamed, reordered or reweighted.

-fuzztape.report=FILE appends one JSON object per line to FILE for a
tool to read instead of the test log. [Machine.Run] writes records,
including when called by exp/prop.Check. [Machine.Fuzz] writes none,
even for a failing input or a -fuzztape.replay token. A relative FILE is
resolved in the package directory, where go test runs each test binary,
so give an absolute one when testing several packages; their binaries
append to it without interleaving lines. FUZZTAPE_REPORT sets the file
in test binaries too. Use it with go test -count=1 ./... when some
packages do not import fuzztape and would reject the flag. The -count=1
forces cached tests to run again. Readers should ignore unknown fields.
The version "v" changes only if an existing field changes meaning.

Every record has these fields:

  - "v" (number): the format version, 1.
  - "kind" (string): "failure", "pass", "rejected" or "health".
  - "package" (string): the import path of the package under test,
    omitted when the test binary carries no build information.
  - "test" (string): the test's name, without the subtests fuzztape
    adds, such as case0042 or seed/<file>.

A "failure" record describes an input Run reports as failing:

  - "source" (string): where the input came from: "search" for Run's
    random cases, "seed" for a saved corpus file, "replay" for a
    -fuzztape.replay token.
  - "phase" (string): the [Phase] that failed, such as "apply".
  - "op" (number): the failing op's index, as in [Failure].
  - "message" (string): the failure message. For a search failure it
    is the shrunk input's, unless the test's deadline left no time to
    run that input again, when it is the unshrunk one's.
  - "format" (string): the unexpanded format string of the failing
    call, which with "site" identifies the failure without its values;
    omitted when empty.
  - "site" (string): the file:line of the failing call, relative to
    the module root; omitted when unknown.
  - "panic" (string): the type of the panic value; omitted unless the
    input panicked.
  - "ops" (array): the ops the input selected, each an object with
    "name", "args", "outcome" ("applied", "rejected" or "failed"),
    "reason" and "state", as in [Record]. "args", "reason" and "state"
    are omitted when empty. The array is empty if there was no time to
    run the shrunk input again.
  - "shrunk_from" (number): the op count before shrinking; omitted
    unless shrinking removed ops, so never present in a seed or replay
    record.
  - "token" (string): the replay token.
  - "replay" (string): the go test command that replays the token.
  - "corpus" (string): the saved input file, relative to the package
    directory; omitted from a replay record, and when saving failed.

A "pass" record reports a replay token whose replay passed: "source"
("replay") and "token" (both strings). A "rejected" record reports a
replay token that gives no verdict, because it does not decode, names
another test, or replayed other ops than it records: "source"
("replay"), "token" and "reason" (all strings). The test fails. A
replay that -test.run filtered out or -failfast skipped writes no
record.

A "health" record holds the census Run takes after its random cases
pass:

  - "summary" (string): the census line Run logs.
  - "counts" (object): the summary's numbers, as integers: "cases",
    "valid", "rejected", "no_op_enabled", "overrun", "ops_selected"
    and "ops_rejected".
  - "ops" (array of objects): per op, in the Machine's order, its
    "name" and, summed over cases, the steps at which its When held
    ("enabled"), and the times it was "selected", "applied" or
    "rejected" (called [T.Rejectf]).
  - "notes" (array of strings): observations that did not fail the
    test; omitted when there are none.
  - "failures" (array of strings): the checks that failed; omitted
    when there are none.
  - "failed" (boolean): whether a check failed the test.

Compiled with -gcflags=<module>/...=-d=libfuzzer, a test binary has
edge counters, and [Machine.Run] guides its search by them without
being asked: it keeps the cases that reach new code and mutates them.
Its seed line then says "guided", and a seed names the same cases only
for the same build. Saved inputs replay the same either way. The fuzztape
command's test subcommand builds a test binary this way, and also turns
on comparison guidance by default: Run then rewrites the choices whose
values instrumented code compared against a constant or another value,
so it gets past magic numbers and strings. Both need Go 1.26 or 1.27.
With another Go version, "fuzztape test" says so and runs unguided.

A passing random case runs without a subtest of its own, so go test -v
prints a few lines per Run, not one per case; a failing case is
reported in a subtest named for it, such as TestStack/case0042.
-fuzztape.subtests runs every case in its own subtest, as does a
-test.run pattern containing a '/'.

Every fuzztape setting is a -fuzztape.name flag in a go test binary. A
program that runs tests some other way, such as through testing.Main,
has no fuzztape flags and takes the same values from the environment
instead: FUZZTAPE_SEED, FUZZTAPE_FAILURES, FUZZTAPE_SUBTESTS,
FUZZTAPE_SHRINK, FUZZTAPE_REPLAY and FUZZTAPE_REPORT.

Setting [Machine.Bubble] runs each case inside a [testing/synctest]
bubble: time is virtual, and the bubble's exit check turns every case
into a goroutine-leak check.

While a [runtime/trace] is being recorded, as under go test -trace,
each applied op runs in a trace region named "fuzztape.op/" followed
by the op's Name, and each Check in one named "fuzztape.check". The
sched subpackage adds "sched.release/" regions for the goroutines it
releases.

# The T

Ops, Init, and Check receive a [T]: the tape they draw from and the
failure reporting of the test running them, in one value. Report a
violation with [T.Fatalf], abandon an op that turns out not to apply
with [T.Rejectf], and assert what should hold once the sequence has
settled from [T.Cleanup]. Report a metric the failure depends on, such
as a queue depth or a retry count, with [T.Target], and [Machine.Run]
guides its later inputs toward higher values of it.

T embeds *Tape but not *testing.T, which is deliberate. Embedding the
test would hand every op Run, Parallel, and Skip, each of which either
panics inside a synctest bubble or abandons a sequence mid-flight.

# Subpackages

Each subpackage addresses one way a stateful test can pass while
testing nothing.

  - budget bounds work and resources: an allocation ceiling tied to
    input size, and a ledger that requires every acquire to be matched
    by a release before the sequence ends.
  - corpus loads seed inputs from a directory and reports the ones that
    no longer decode to a distinct op sequence.
  - crashfs models a writable file system subject to power cuts.
  - faults injects tape-driven faults into streams, connections, files
    and individual calls.
  - history writes a [Machine.Exec] history as NDJSON for TLA+ trace
    validation, ending with a marker that makes a truncated trace
    detectable, and reads one back.
  - linear checks that a concurrent history is linearizable, for the
    overlapping operations a per-op comparison cannot judge.
  - model checks a system under test against a reference implementation
    or a second real one, comparing results and not only state.
  - repro turns a failing input into a test you can paste.
  - sched makes goroutine interleaving a tape decision, so a race
    reproduces from its corpus file and shrinks; its Explore runs a
    fixed workload under every ordering of its dependent operations.
  - splice builds seeds by crossing corpus inputs at the operation
    boundaries [Result.Splits] records.
  - stats counts how often each op actually runs, turning a machine
    that has silently stopped exercising an operation into a visible
    gap.
  - tlaplus checks a recorded execution against a TLA+ specification,
    for contracts that allow more than one correct state.

The experimental packages under exp may change or disappear.
Use exp/prop for single-input properties, exp/gen and exp/regexgen
for generators, exp/steer to propose inputs during a search, and
exp/extcoverage and exp/cmd/covgen to feed foreign coverage to go test -fuzz.

Command fuzztape runs every fuzz target in a module, which go test
cannot: -fuzz takes one target in one package per invocation. Its test
subcommand runs go test built for coverage-guided [Machine.Run].

# Go version

The module builds with Go 1.26 and later. Under Go 1.27 and later it
additionally provides generic methods — [Tape.Draw], [Tape.Pick],
[Tape.OneOf], and [Gen.Map] — for left-to-right composition. Those
methods are compiled only by a 1.27 or later toolchain, and this
documentation is built by one, so it lists them unconditionally: code
that must build under 1.26 has to call generators directly as g(tape)
and use the free functions [Pick], [OneOf], and [Map] instead.

# API stability

This package is pre-v1 and its API is not yet stable. It may change
without notice.
*/
package fuzztape
