# Changelog

## v0.8.0 (2026-12-30)

  - `faults.Point` lets a call fail once or keep failing across retries,
    immediately or after a chosen number of successful calls.
    `faults.FailOp` draws the fault from the tape.
  - `Machine.ShrinkWithObserver` calls a function with a copy of each
    input the shrinker accepts as an improvement. It skips rejected
    attempts and rechecks.

## v0.7.2 (2026-12-30)

  - A predicate passed to `Machine.Shrink` now receives the same
    `Result.Splits` op offsets as `Machine.Exec` for each input.
    The slice was always nil, so a predicate that checked the
    boundaries could reject even the starting input.

## v0.7.1 (2026-12-17)

  - `T.Target` called from a goroutine no longer races with the
    execution recording which op reached each label's best score.
  - `crashfs.FS.SyncDir` no longer loses an entry synced before the
    directories above it, or the file it removes, are durable: the
    entry now survives a crash if they do. A synced rename commits the
    file with it, as on a journaling file system: the file survives at
    its new name even if its creation was never synced. Syncing a
    directory no longer makes its own entry in its parent durable;
    that takes a sync of the parent, as `MkdirAll` documents. A test
    that relied on it now draws one more choice at `Crash`, so its
    saved inputs may decode differently.
  - A `crashfs` file removal that survives a crash no longer deletes a
    newer file that a synced rename put in its place.
  - `Machine.ExecTest` called inside a synctest bubble, where it cannot
    create its own, now reports a `PhaseInit` failure saying so. It
    reported a goroutine left blocked after an input that never ran.
  - With `-fuzztape.failures=all`, the cases `Machine.Run` tries after
    its first failure see the test's name in `T.Name`, as earlier cases
    do. They saw "", so a machine that used the name could report a
    failure that does not happen under the test.

## v0.7.0 (2026-12-17)

  - **Removed `Machine.Trace` and `Machine.Splits`**, deprecated since
    v0.4.0. Use `Machine.Exec`: the `Name`, `Outcome` and `Reason` of
    its `Records` replace `Trace`, and `Result.Splits` replaces
    `Splits`. For a `Bubble` machine, use `Machine.ExecTest`. A replay
    token recorded on v0.6.0 in a user subtest named `trace` or
    `splits` holds only the parent test's name and is now rejected in
    that subtest; record it again.
  - `T.OmitState`, called from `Init`, stops replays and failure reports
    from formatting the state after each op: `Record.State` stays empty
    and the op log shows no states. Use it when formatting the state
    would race with goroutines the ops start.
  - A failure's op sequence counts only ops. A panic in `Init` or
    `Check` adds a note line after the ops, and seed replay and
    `-fuzztape.replay` no longer count that note: a `Check` panic after
    one op now logs "op sequence (1 ops)", not "(2 ops)". The search
    report now shows the note too, and a sequence with no ops and no
    note ends at the header line.
  - Experimental `exp/racesched` is a variant of `sched` under which
    -race reports races between the goroutines it schedules. Run the
    machine through `racesched.Wrap` and start the test binary with
    `racesched.Main`. It calls `T.OmitState` for each case.

## v0.6.0 (2026-12-13)

  - `Machine.ExecTest(t, data)` runs one input and returns its `Result`.
    With `Bubble` set, it creates a synctest bubble. If the input leaves
    a goroutine blocked, the result reports a cleanup failure unless
    the input already failed.
  - `Machine.OnExec` observes each execution by `Run`, `Fuzz` and `Replay`,
    including seed and token replays and attempts to shrink a failure.
    Copy any input bytes you keep.
  - `Record.State` holds the state after the op, formatted with `%v`, for
    seed and token replays and the result passed to `Machine.OnFailure`.
    It is empty during search and shrinking and in results from `Exec`
    and `ExecTest`. If you use unkeyed `Record` literals, name the fields.
  - Version 1 health records in `-fuzztape.report` now include `counts`
    for the totals and `ops` for each operation's enabled, selected,
    applied and rejected counts, in machine order. The `summary` text
    is unchanged.

## v0.5.0 (2026-12-12)

### Upgrading from v0.4.0

Every behavior change an existing v0.4.0 user may notice:

  - **Health checks are on by default.** After every passing Machine.Run
    of at least 20 random cases (Health.MinCases), Run now fails if too
    many cases were rejected (default MaxRejected 0.5), too many op
    selections called Rejectf (default MaxRejectedOps 0.9), too many
    cases overran during Init or the first op (default MaxOverrun 0.2),
    or any op never applied. A machine that used to pass by testing
    almost nothing will now fail. Loosen individual checks or switch
    them all off with the existing Machine.Health fields:

    ```go
    // Loosen specific checks:
    Health: fuzztape.Health{
        MaxRejected:    0.8,
        AllowUnapplied: []string{"drain"},
    },

    // Switch all health checks off:
    Health: fuzztape.Health{
        MaxRejected:    -1,
        MaxRejectedOps: -1,
        MaxOverrun:     -1,
        AllowUnapplied: []string{"*"},
    },
    ```

  - **Machine.Name defaults to the test name.** A failing Machine.Run
    with an empty Name now saves its shrunk input under
    testdata/fuzz/<escaped-test-name>/ (with '/', '%', '#' and
    Windows-reserved characters escaped as %XX, and #2, #3 for
    subsequent unnamed Runs in the same test) and replays it on the
    next run. In v0.4.0 an empty Name saved nothing. Set Name to a
    fuzz target's name to share a corpus with go test -fuzz.

  - **Choice-level shrinking is the default.** Failing inputs now
    shrink by editing decoded choices (ops, integers, lengths, spans)
    before falling back to byte passes. Pass -fuzztape.shrink=bytes
    to use the v0.4.0 byte-only shrinker.

  - **Seeds come from the clock.** Machine.Run seeds its random cases
    from the clock and logs a rerun command. Pass `-fuzztape.seed=<n>`
    to replay a specific numeric seed, or `-fuzztape.seed=name` to
    derive a deterministic seed from the test name (for reproducible
    CI gates).

  - **go test -short scales random cases.** When a Machine.Run asks for
    more than 50 random cases under `go test -short`, it runs
    max(iters/5, 20, Health.MinCases) random cases and logs the
    reduction. Every saved corpus input is still replayed.

  - **cmd/fuzztape CLI changes.** `fuzztape matrix` now emits package
    patterns (such as `.`, `./corpus`) in its JSON `pkg` field rather
    than full module import paths, and `fuzztape run` rejects any
    `-time` value that is not positive (exiting with status 2).

  - **fuzztape test guides Machine.Run, comparisons included, by
    default.** On Go 1.26 and 1.27, `fuzztape test` builds with edge
    counters and the comparison overlay, and Run guides its search by
    both. There is no flag to turn comparison guidance off; run go test
    directly for a build without it. A guided seed names the same cases
    only for the same build. With any other Go version, `fuzztape test`
    prints "fuzztape: no guidance: ..." and runs go test unguided; it
    never fails the build.

  - **Saved failing inputs from v0.4.0 may replay to different values.**
    Zero-centered IntRange shrinking, equal-choice fixed-width integer
    decoding, and per-character string spans change how some byte
    sequences decode.

  - **Machine.Run reports only failing cases in caseNNNN subtests.**
    A passing random case no longer runs in a subtest of its own, so
    go test -v prints a few lines where it printed about a thousand,
    and a -test.run pattern naming a passing caseNNNN matches nothing.
    Pass -fuzztape.subtests to run every case in a subtest. An op that
    calls FailNow, SkipNow or runtime.Goexit on the test's own
    *testing.T now ends the test rather than a subtest.

  - **A negative Op.Weight is an error.** It is reported when the
    machine is validated; v0.4.0 counted it as 1.

  - **Result has unexported fields.** Result gained unexported fields,
    so an unkeyed composite literal of Result no longer compiles, and
    go-cmp needs cmpopts.IgnoreUnexported(fuzztape.Result{}) to compare
    two Results.

### Deprecated

  - Machine.Trace and Machine.Splits, deprecated in v0.4.0, remain in
    v0.5.0, although v0.4.0 said they would be removed in it. They will
    be removed in v0.7.0. Use Machine.Exec.

### Packages and replay

  - Machine.EncodeReplayToken executes the input again to record the
    selected operations. DecodeReplayToken returns the test path and bytes.
  - faults adds FailReadAfterOp and experimental Conn and FS wrappers.
    The new crashfs package models power loss, torn writes and durability.
  - Experimental packages under exp may change or disappear. prop.Check
    checks a single-input property. gen and regexgen generate values.
    steer.Run offers proposed inputs to the same search as Machine.Run.
    extcoverage and exp/cmd/covgen connect foreign coverage to Go fuzzing.
  - Use keyed Machine literals. Machine now contains private state.

### Changes

  - `func (m Machine[S]) Shrink(data []byte, fails func(Result) bool) []byte`
    shrinks an input without a testing.T.
  - `func (t *T) Feature(kind string, key uint64)` reports a coverage
    feature that guides Run's search like a new edge.
  - `func (t *Tape) Remaining() []byte` and `func (t *Tape) Advance(n int)`
    hand the unread input to a consumer outside the tape, such as a
    subprocess or a C library, and consume what it used.
  - `func (t *Trace) Assert(inv string) error` in tlaplus checks a state
    predicate in every state a trace may be in, returning an
    `*InvariantError`.

  - **Replay tokens are verified.** A token records the op names its
    run selected and a hash of the op table. A replay that selects
    other ops fails the test as incompatible, instead of passing by
    replaying some other sequence.
  - **Rerun commands name the test and its build.** The rerun and
    replay commands that Run and Fuzz print give the package path,
    the -tags and -race the test binary was built with, and a -run
    pattern for the full subtest path, as in
    `go test -race example.com/m -run '^TestX$/^raft$' ...`. A replay
    token records that test path, and replaying it in another test
    fails ("replay token is for test X, not Y") instead of passing by
    running some other test's machine.
  - **Fuzz honors -fuzztape.replay** and prints a replay command for a
    failing input.
  - With **-fuzztape.report=FILE** or FUZZTAPE_REPORT, Run
    appends one JSON line per failure ("failure"), replay verdict
    ("pass" or "rejected") and health check ("health"). Machine.Fuzz
    writes no records. See the package documentation for the fields.
  - A failing seed now logs a replay command, and seed and token
    replays log their op sequence with states.
  - **Shrinking reaches smaller results:** byte passes repeat to a
    fixed point, op deletions that need a repair are tried, and a
    shrunk input is confirmed with up to 16 replays when they are
    cheap. Near its deadline Run tries only op deletions. The deadline
    can interrupt this pass while the input still has removable ops.
  - T.Feature records at most 1024 distinct keys of one kind.
  - history.Read rejects a line carrying a field of the other line kind
    instead of ignoring it.

  - **Replay tokens.** A failing Machine.Run prints a rerun command with
    -fuzztape.replay=ft1_..., a self-contained token holding the seed and
    the shrunk input, checked by CRC-32C. With the flag, Run executes
    exactly that one case: no search, no shrinking, no corpus writes. A
    corrupt token or one from an unknown version fails at once.

  - **Shorter shrinks and a clearer failure report.** After the shrinker
    converges, a new pass deletes one span and raises another integer
    choice in the same step, which escapes minima such as three Add(1)
    ops where deleting any one breaks a threshold. The report now prints
    the shrunk op sequence first, with a "shrunk N ops -> M ops" header,
    then the replay command, then the raw bytes and draws; it no longer
    prints the unshrunk sequence.

  - **Search changes.** These change what a given -fuzztape.seed draws,
    but not how saved inputs replay or shrink:
      - A Machine that reports T.Target scores also mutates the suffix
        after the op that last raised its best score.
      - A guided Run of fewer than 500 cases takes no inputs from the
        guide in its first half and only comparison mutants after it.
      - Until some input has scored with T.Target, a stateful Machine no
        longer splices passing inputs. Instead half its fresh inputs
        copy an earlier op's arguments, or an earlier draw of the same
        kind and bound, over a later one.

  - **State in failure reports.** The final replay of a shrunk failure
    prints each op with the state after it, formatted with %v, so a
    String method on the state controls what is shown. Search and
    shrinking format nothing.

  - **Failures grouped by panic type.** A panic now counts as a
    different failure from one of another type at the same site. With
    -fuzztape.failures=all the summary is one line per failure: hits,
    file:line, phase, shrunk op count and replay token.

  - **One rule for settings.** Every setting is a -fuzztape.name flag
    in a go test binary: seed, failures, subtests, shrink and replay.
    A program that runs its tests through testing.Main has no fuzztape
    flags and reads FUZZTAPE_SEED, FUZZTAPE_FAILURES, FUZZTAPE_SUBTESTS,
    FUZZTAPE_SHRINK and FUZZTAPE_REPLAY instead. A malformed value fails
    the first Run.

  - **Agent skill.** skills/fuzztape/SKILL.md describes how a coding agent
    should write and debug fuzztape tests.

  - Machine.Run is coverage-guided when the test binary is compiled with
    -gcflags=<module>/...=-d=libfuzzer: it keeps each passing case that
    reached a new edge and mutates it. There is no option; a plain build
    has no counters and draws exactly the cases it did before. The seed
    line says "guided" and its rerun command carries the gcflags; a
    census reports cases kept, edges seen and edges masked as flaky.
    Counters are read on go1.26 and go1.27 only, a ceiling the build
    enforces; past it, a -cover build is guided by testing.Coverage.
    Run logs why it is unguided when the build asked for -d=libfuzzer
    and got no counters (inlined code), when fuzztape itself is
    instrumented, or when another guided Run holds the counters.

  - With the -overlay that `fuzztape test` writes for
    internal/fuzz/trace.go, a guided Run also records the operands of
    the comparisons instrumented code makes and rewrites the choices
    that decoded to one operand into the other (cmp-to-choice, after
    REDQUEEN). The overlay is written only for a trace.go whose content
    fuzztape knows, and not for a GOROOT in the module cache, where the
    go command refuses overlays; `fuzztape test` says why when it skips
    it. Comparison mutants are bounded so they cannot crowd out the
    rest of the search: they are at most one in four of the inputs the
    guide supplies; a comparison yields mutants once per Run (a
    constant comparison by site and constant, any other by site and
    both operands); and the set of comparisons tried is forgotten at
    65,536.

  - `fuzztape test [go test flags] [packages]` runs go test built for
    guidance: -gcflags=<module>/...=-d=libfuzzer, which leaves the
    standard library and fuzztape uninstrumented, plus the comparison
    overlay where the toolchain allows one. Past the Go 1.27 ceiling it
    says it is running unguided and does so.
    In a go.work workspace it instruments every workspace module.

  - The health check counts only the cases Run drew itself, not the
    inputs coverage guidance derived from earlier ones. A guide-derived
    input repeats its parent's op selections, so a guided run that
    served many of them could fail a healthy machine with "op never
    selected".

  - Random search: Machine.Run draws a random subset of ops for some
    cases (swarm testing), ramping that share up on stateful machines
    as a run goes on; sizes random tapes so most cases reach MaxOps;
    mutates whole ops (delete, duplicate, swap, move, splice) as well as
    bytes, concentrating edits near the op of the last T.Target
    improvement; splices spans nearer each other on long tapes; and at
    generation time clusters wide integers around small values and
    biases strings toward low-entropy and small-alphabet values.
    Neither bias touches the draw that selects an op, so on a machine
    with more than 256 units of op weight the swarm's selection stands.

  - Shrinking adds choice passes: deletion of a range of choices
    outside any span, shifts of same-bound, coupled same-sign and
    cross-bound choices, redistribution across bounds, and a probe of
    small values for predicates that are not monotonic. The byte
    fallback deletes ops again after lowering bytes, so a lowered byte
    that splits one failing op in two no longer leaves a passing op in
    front of it.

  - T.RecordArgs(args) sets the text Exec reports in the current op's
    Record.Args, so an op built with OpOver, whose argument comes from
    the state, can name what it did. NewRecordedOp now uses it.

  - Machine.OnFailure, if set, is called by Run with each shrunk failing
    input and the Result of executing it, after the input is saved. It
    is where a test turns a failure into a regression test (with the
    repro package) or a replayable script.

  - Tape.Span(name, fn) groups the tape choices drawn during fn under
    label name and records the span's starting byte offset for
    shrinking, so hand-written Gen functions and single-op nested loops
    can shrink by deleting whole unnecessary steps. Because T embeds
    *Tape, t.Span works on *T as well.

  - Search and shrinking: random inputs grow long enough for a Machine
    to reach MaxOps; values drawn earlier in a case are sometimes reused
    by later ops; targeted search mutates one recorded choice at a time
    and keeps only the consumed part of the best input; spans are not
    spliced into rejected or single-op cases; and the choice shrinker
    shifts a window of related choices together. Bugs that need a value
    to repeat, or a long run of ops, are found in far fewer cases.

  - IntRange(lo, hi) now shrinks toward 0 when lo <= 0 <= hi and toward
    the bound nearer 0 otherwise; Int8..Int64 and Uint8..Uint64 draw
    two choices on every branch with direct values first so failures
    like x > 100 shrink to 101 rather than MaxInt.

  - StringASCII and StringUTF8 open a span around each character so the
    choice shrinker can delete individual characters without misaligning
    later draws.

  - Machine.Run runs a passing random case without a caseNNNN subtest
    of its own, so go test -v on a passing 500-case Run prints a few
    lines rather than about a thousand. A failing case is still
    reported in a caseNNNN subtest, where the input runs once more so
    the report keeps each Errorf's file:line, the case's Logf lines and
    a panic's stack. -fuzztape.subtests runs every case in a subtest,
    as does a -test.run pattern containing '/'. An op that calls
    FailNow, SkipNow or runtime.Goexit on the test's own *testing.T now
    ends the test rather than a subtest, and Run fails it with a
    message saying so. T.Name in such a case is the test's name.

  - The draws report of a shrunk failing input prints the source line
    of each draw after its file:line, and lists under "notes:" the
    lines the input logged with T.Logf, which the shrunk input's own
    execution used to discard.

  - A failing Machine.Run with no Name saves its input under
    testdata/fuzz/ and the test's name, with '/', '%', '#' and the
    characters some file systems reject written as %XX, so
    TestX/sub saves under testdata/fuzz/TestX%2Fsub, and replays it on
    the next run. A second Run in the same test with no Name uses
    TestX#2, a third TestX#3. It used to save nothing.

  - Machine.Fuzz logs a Machine.Name that is not the fuzz target's
    name: go test keeps the target's corpus under its own name, so the
    target and Machine.Run then use different corpora.

  - Under go test -short, Machine.Run runs a fifth of its random cases
    when it would run more than 50, but no fewer than 20 or
    Health.MinCases, and logs that it did. Saved inputs are all still
    replayed.

  - Under go test -artifacts, Machine.Run writes each failing input it
    saves, and its draws report, to the test's artifact directory as
    <hash>.tape.bin and <hash>.draws.txt.

  - While a runtime/trace is recorded, as under go test -trace, each
    applied op runs in a trace region named fuzztape.op/<Name>, each
    Check in fuzztape.check, and each sched release in
    sched.release/<label>.

  - The op sequence a failing input logs, and its draws report, show a
    NewRecordedOp op with its argument, as add(3).

  - A negative Op.Weight is an error, reported when the machine is
    validated; it used to count as 1. Pick with no options panics with
    "fuzztape: Pick called with no options".

  - A shrunk input ends at the last byte its op sequence read. Byte
    shrinking could leave bytes behind that no choice read.

  - sched.Explore runs a fixed goroutine workload under every ordering
    of its dependent operations, using dynamic partial-order reduction
    to skip orderings that only swap independent ones, and
    Scheduler.YieldAt labels the operation that follows a yield for
    Explore's dependency function. A schedule that fails ends the
    test, and one still releasing goroutines after 10,000 steps fails.

  - The cleanup sched.New registers releases the goroutines still
    parked in the order they started, without reading the tape. It used
    to pick them from whatever bytes the input had left, which recorded
    scheduling choices after the sequence had ended.

  - linear.Op.Expect names the result a pending operation would have
    returned had it taken effect, for an operation whose legal result
    is not the zero value, such as a withdrawal that returns true.

  - linear.Check no longer lists a pending operation that it placed as
    having had no effect in the order it returns.

  - linear's search gives up after 1,000,000 steps rather than running
    for the life of the test. linear.Check panics then, as it does for
    a history of more than 64 operations, and linear.Assert logs that
    the history is undecided and passes.

  - model.Op and model.OpFunc give each op its own failure format, so
    under -fuzztape.failures=all mismatches in two ops are two
    failures, not one.

  - budget.Ledger.Check reports leaks and unmatched releases as
    separate errors, so -fuzztape.failures=all counts them as two
    failures. budget.Alloc's ceiling saturates rather than wrapping
    when perInputByte or overhead is very large.

  - fuzztape matrix prints each pkg as a package pattern relative to
    its directory argument, such as "./corpus", where it printed the
    directory, "corpus" or "<dir>/corpus". CI workflows that rewrote
    the field can use it as is. fuzztape run rejects a -time that is
    not positive before running anything.

  - T.Target guides Machine.Run by stepping the integers the best input
    decodes to, by powers of two up and down, as well as by editing its
    bytes, after Hypothesis's and Hegel's target optimizer. Byte edits
    break the tape's variable-length integer encodings, so guidance
    toward one value among many rarely reached it: a test scoring
    closeness to one value in 2^30 now fails within 1000 cases at
    every one of 40 seeds, where it failed within 5000 at none.

  - Once a machine has reported a T.Target score, Machine.Run follows
    each random case that passes with a span mutant of it: the input
    with the arguments of one op copied over those of another op of
    the same name, or one drawn value over another of the same kind
    and bound, after Hegel's span mutation. This reaches failures that
    need two ops to agree on a value, which random inputs never
    repeat. Steering a machine whose ops take no arguments draws a
    different mutation stream than before, so which seeds find a given
    bug moves. A mutant depends on what the case before it decoded
    to, so for such a
    machine a seed reproduces Run's cases only if the machine decodes
    an input the same way every time, and a -test.run pattern that
    selects one case no longer selects the input it had. A machine
    that never calls Target gets the same random stream as before.

  - A shrunk input must fail as reliably as the input it came from: on
    each of four replays if the input failed on each of four, and on
    one of four if the input also passed. A failure that reproduces
    every time is no longer traded for a smaller one that reproduces
    only sometimes. A deterministic machine now pays four replays at
    each end of a shrink rather than one.

  - When a shrunk input does not fail as reliably as the input it came
    from, shrinking tries the last three smaller inputs it kept on the
    way, newest first, and reports the first that does, rather than the
    original input.

  - Shrinking keeps time before the test's -timeout deadline for the
    replays that confirm its result and for the draws report, and does
    not start an execution that might not finish before the deadline.
    The failing input is saved before the draws report runs.

  - Shrinking keeps the failure the case that found the input reported,
    rather than the failure of its first replay. A replay that failed
    differently, as a nondeterministic machine's can, set the identity
    to another bug, which was then shrunk and saved as this one.

  - Shrinking a Bubble machine, and the draws report of its shrunk
    input, run each execution in a bubble directly rather than in a
    subtest. Under go test -failfast every subtest after the first
    failure was skipped, so the failure looked as if it did not
    reproduce, was saved unshrunk, and its draws showed no ops.

  - go test -fuzztape.failures=all makes Machine.Run keep searching
    after its first failure and report, shrink, and save each failure
    of a different kind (another reporting site, format string,
    phase, or panic type), so a common bug does not hide a rarer one. Failures of a
    kind already found are counted, not reported again, and the search
    stops halfway to the test's deadline. The default is still to stop
    at the first failure, as Hegel does. A Bubble machine, or any
    machine under go test -failfast, stops at its first failure either
    way.

  - Machine.Run stops a run early once its rejected or overrun ratio
    has failed the health check: when the remaining cases could not
    bring it back under the limit, or when a Hoeffding bound puts the
    chance that a healthy machine shows that ratio under one in a
    million. A machine that rejects every case fails after 42 of 1000
    cases rather than after all 1000. It never stops before 20 cases.

  - Machine.Run logs its seed with the go test command that reruns it:
    "fuzztape: seed N (rerun: go test -run '^TestX$' -fuzztape.seed=N)".
    -fuzztape.seed=name derives the seed from the test's name, so a test
    draws the same inputs on every run, for deterministic PR gates.
    The default is still a fresh seed per run, also spelled
    -fuzztape.seed=random: in Go most repositories run no continuous
    -fuzz job, so repeated go test and CI runs are where Run explores.
    -fuzztape.seed=0 now means seed 0 rather than "derive one".

  - Machine.Run confirms a failure before shrinking it and before
    saving it, as Hegel does. It replays the failing input up to four
    times to learn how it fails; if no replay fails, Run logs that and
    saves the input unshrunk.
    Shrinking used to accept any failure in that case, and so could
    report an unrelated bug. The shrunk input is replayed up to four
    times as well, and if it never fails the same way Run saves the
    original input instead. A deterministic machine pays one replay at
    each end. An input Run could not shrink is logged as "failing
    input, not shrunk".

  - Machine.Run shrinks a failing input by editing the choices it
    decodes to (op selections, integers, lengths, bytes), then runs the
    byte passes as a fallback. On fuzztape's benchmark of planted bugs
    it reaches the known minimum in 110 of 110 shrinks, against 24 for
    the byte passes alone, in fewer attempts overall (8,217 against
    11,009) though more on some cases. A single shrink can make up to
    980 attempts where the byte passes made about 380.
    -fuzztape.shrink=bytes shrinks with the byte passes alone.

  - Machine.Run checks the health of a passing run, after Hypothesis's
    health checks. It fails when more than half of its random cases
    applied no op (every selected op rejected, or no op's When held),
    when more than 90% of all op selections were rejected, when more
    than a fifth of its cases ran out of input during Init or the first
    op, or when some op never applied. The checks need 20 random cases;
    a shorter run logs that it skipped them. Machine.Health sets the
    thresholds, that minimum, and the ops allowed never to apply. Run
    also logs the census of its cases. A machine that relied on an op
    never running must now name it in Health.AllowUnapplied. Cases a
    -test.run pattern skips are not counted, so -test.run 'TestX/seed/'
    replays only the seeds without failing the checks.

  - Shrinking stops after five minutes, or halfway to the test's
    -timeout deadline if that is sooner, and reports the smallest
    failing input found by then. A machine over real sockets or real
    time could shrink past go test's -timeout, which killed the test
    before it printed or saved the failing input.

  - faults.ReadWriter.FailReadAfter fails a read after a chosen number of bytes. FailRead fails the first
    read, which in a protocol that reads a preamble first (an HTTP
    upgrade, a TLS handshake) is the preamble, never the reply to a
    request the peer has already acted on. Once it fires, the error is sticky:
    every later Read of the ReadWriter returns it, as after a
    reset, until Reset or another FailReadAfter. A one-shot error hung
    net/http clients: bufio.Reader.ReadLine drops an error that arrives
    with part of a line, and the next Read waited on the open connection.

### Known costs

  - Comparison guidance slows a guided Run on code whose comparisons it
    cannot use: on fuzztape's computed-arithmetic control, about 1.5
    times the wall time of a Run guided by edges alone (1.15 to 1.7
    times across runs; the ratio moves with machine load).
  - With comparison guidance bounded, finding a magic value takes 1.3
    to 4 times as many cases as it did with an unbounded queue, the
    price of leaving most cases to the rest of the search, which a
    stateful machine needs.
  - A comparison is marked tried the first time a Run sees it, even if
    no choice in that input matched it, so a magic constant first
    compared on an unsuitable input is not used again in that Run. On
    fuzztape's fixed-width uint32 magic target, comparison guidance
    finds the value on 10 of 20 seeds, where an unbounded queue found
    it on 19.
  - Guidance stops at Go 1.27: past it `fuzztape test` runs unguided
    until a release reads the new toolchain's counters.
  - A guided seed reproduces its cases only for the same build, and
    instrumenting Machine's generic code in the user's package means an
    engine change can move which seeds find a bug.

## v0.4.0 (2026-11-28)

Deprecated:

  - Machine.Trace and Machine.Splits are deprecated in favor of
    Machine.Exec, whose Result carries the same op names (Records) and
    offsets (Splits). Call Exec inside synctest.Test for a Bubble
    machine. They will be removed in v0.5.0.

Breaking changes:

  - T.Reject is renamed to T.Rejectf to match Go's Printf-style naming
    convention alongside T.Errorf, T.Fatalf and T.Logf.

  - Phase constants are prefixed with Phase: PhaseInit, PhaseApply,
    PhaseCheck and PhaseCleanup replace Init, Apply, Check and Cleanup.

  - Package trace is renamed to repro, trace.Write is renamed to
    repro.WriteFile, and trace.Repro is renamed to repro.Source. The
    three take a repro.Test, with named fields for the package, test
    name, machine expression, data and ops, in place of five or six
    positional arguments. repro.Source and repro.File return (string,
    error), with an error when the test does not make valid Go; they
    used to return the unformatted source.

  - corpus.WriteFile is renamed to corpus.Save.

  - (*budget.Ledger).Balanced is renamed to (*budget.Ledger).Check.

  - Machine.Exec fails a Bubble machine at PhaseInit when it is called
    outside a synctest bubble, instead of running it without fake time
    and without the bubble's exit check. Wrap such calls in
    synctest.Test:

        synctest.Test(t, func(*testing.T) { res = m.Exec(data) })

  - The sut and model callbacks of model.Op, model.OpFunc and model.Do
    take the op's *fuzztape.T first: func(t *fuzztape.T, s S, v A) R.
    A sut can reject the op with t.Rejectf before changing anything,
    and the model then does not run. Add a leading *fuzztape.T
    parameter (or _) to existing callbacks.

  - linear.Op's Name, In and Out fields are unexported. An Op is a
    handle from History.Start that is ended with Done; nothing outside
    the package needs to read or set them.

  - (*linear.Op).Done no longer takes a *linear.History parameter. Each
    Op is bound to the History that created it via History.Start, and
    Op.Done(out) panics if called on an unstarted Op or more than once.

Fixes:

  - Fixed data races in Machine execution, execReporter temp-dir
    tracking and T.Cleanup registration, and documented T's unusable
    zero value and T.Rejectf's single-goroutine constraint.

  - Machine.Run, Machine.Fuzz and Machine.Exec validate Machine.Init,
    Machine.Ops and Op.Apply eagerly so misconfigurations fail
    immediately without shrinking or writing corpus files.

  - Weighted clones its input slices so later caller mutations do not
    alias the generator.

  - linear.Check, linear.Assert and (*linear.History).String snapshot
    recorded ops by value under the history mutex, eliminating data
    races with concurrent Start/Done calls and the TOCTOU check on the
    64-op limit.

  - sched.Scheduler preserves a goroutine's name across Yield so Order
    reports the goroutine's name instead of "yield", and documents LIFO
    T.Cleanup ordering on sched.New.

  - faults.DropOp panics eagerly when max <= 0, faults.ShortWriteOp
    panics when max == math.MaxInt, and splice.Delete panics on
    out-of-range [i, j) indices instead of duplicating bytes.

  - repro.WriteFile checks go/format.Source errors rather than writing
    unformatted invalid Go, and history and model consistently prefix
    returned errors and failure messages with their package names.

  - Package tlaplus fixes crashes, hangs, bounds and determinism bugs:
    guards ASSUME against variables, primes and UNCHANGED; terminates
    malformed RECURSIVE parameter lists at EOF; avoids int64
    wrap-around at MaxInt64 in interval iteration; bounds parser
    nesting and solveUnchanged recursion; caps Permutations and guards
    function-set size multiplication against 32-bit int overflow;
    tracks explicit finiteness on lazy sets for IsFiniteSet; fixes
    large interval membership; sorts map keys for deterministic errors
    in Spec.With and Spec.observe; defers unsupported LOCAL
    definitions; and uses binary search in Spec.except.

  - Shrinking a Machine.Bubble failure caused by a goroutine left
    blocked at the end of a sequence now reduces the input. The bubble's
    exit panic is recorded as a PhaseCleanup failure, so shrinking can
    tell it apart from a passing input.

  - T.Helper marks its caller for fuzztape's own failure identity, so
    a failure inside a shared assertion helper is attributed to the op
    that called it when shrinking. Previously it forwarded to
    testing.TB.Helper, which marked T.Helper itself and had no effect.
    The file:line go test prints is still inside the helper.

  - Failure sites are attributed correctly when the package is built
    under a module path other than github.com/tmc/fuzztape, such as a
    fork.

  - Machine.Exec returns no Splits for a machine that fails validation,
    instead of [0].

  - budget.Ledger reports a release without an acquire on its own,
    without the "resources outstanding" prefix that implied a leak.

  - (*stats.Report).Log marks itself a helper and no longer holds the
    report lock while calling Logf.

  - history.Read returns the underlying reader error after the end
    marker instead of reporting it as data after the marker.

  - corpus.Audit decodes seeds with Machine.Exec, inside a synctest
    bubble for a Bubble machine, and reports a seed that fails the
    machine on t.

  - The -fuzztape.seed flag is registered only in test binaries, so a
    program that imports fuzztape for Machine.Exec does not get it on
    its command line.

  - cmd/fuzztape forwards -tags to go test, matches cmd/go's Fuzz
    target naming rules (rejecting lowercase after Fuzz, generic
    functions and multi-name parameter lists), parses space-separated
    -tags/--tags in GOFLAGS, runs go test relative to target
    directories so external paths work, normalizes trailing /...
    package patterns (including /...), lets -tags replace the tags in
    GOFLAGS as go test does rather than adding to them, skips a
    directory named _ as go does, and validates subcommands and flags
    before target discovery.

New:

  - (*stats.Report).Check logs the counts and fails the test if any op
    was never applied, replacing the Log-then-Missing block machines
    repeat after Run.

  - Op.WithWeight returns a copy of an op with its Weight set, for ops
    from constructors such as sched.StepOp and the faults ops.
    fuzztape.Pick accepts anything with an IntN method, so an op can
    call Pick(t, opts) with its *T instead of t.Tape.

  - (*faults.ReadWriter).Reset disarms every armed fault, for a
    machine that replaces RW between rounds. faults.ShortWriteOp with
    no errs arms a nil error, reported as io.ErrShortWrite when the
    write is short, instead of panicking.

  - history.Check checks a recorded history against a TLA+
    specification in Go, without TLC: each applied or failed event
    must be a step of the action it maps to, and rejected events are
    stutters. The function mapping an event to its action returns an
    error, so Args that do not parse fail the check.

  - (*Failure).Error implements the error interface.

  - (*tlaplus.StepError).Unwrap exposes the underlying error for
    errors.Is and errors.As.

  - (*stats.Report).Log now accepts interface{ Logf(string, ...any) }
    instead of testing.TB, so *fuzztape.T satisfies it alongside
    *testing.T, *testing.F and testing.TB.

  - Result.Splits exposes the op byte offsets from Machine.Exec for use
    with splice, and (Outcome).String formats record outcomes.

## v0.3.0 (2026-11-20)

Behavior changes:

  - Machine.Splits no longer appends a terminal offset when the input
    ran out inside the last operation. That offset was not a boundary:
    bytes appended there were consumed by the truncated operation
    instead of starting a new one, so splice and Cross grafted onto a
    position that decoded differently on replay. Callers that indexed
    the last element unconditionally now see one fewer offset for a
    truncated tape; the per-operation offsets are unchanged.

  - T.IntN(n) for n not a power of two decodes a byte to the largest
    power of two below n rather than to n-1 in one of its cases, which
    changes which operation some existing corpus inputs select. Corpus
    files stay valid; they may decode to different sequences.

  - Shrinking keeps the failure it started from. A candidate is
    accepted only when its phase, message format and reporting call
    site match the original, so a shrink can no longer wander into an
    unrelated bug the fuzzer never found. A panic's site is the line
    that raised it.

  - sched.Scheduler.Step indexes the parked goroutines in the order
    Go started them rather than the order they reached the scheduler.
    Goroutines that park in the same quiescent interval race to the
    scheduler, so the old order varied from run to run: one input
    replayed in 100 fresh bubbles produced over 50 different
    schedules. Schedules now reproduce. Corpus files stay valid, but
    an input whose parked set was ever in a different order from
    spawn order — any schedule after a Yield — may now release a
    different goroutine for the same byte, as may the end-of-sequence
    drain, which now releases in spawn order.

  - trace.Repro keeps each line of a multi-line op inside the comment.
    An op whose text held a newline, such as a panic value, used to
    produce a file that did not compile.

  - IntRange panics when hi-lo+1 overflows int instead of silently
    returning values outside [lo, hi].

  - cmd/fuzztape honors build constraints and GOFLAGS tags when
    discovering targets, resolves renamed "testing" imports, skips
    nested modules, and reports files it could not classify on stderr,
    exiting non-zero after doing the rest of the work.

New:

  - Machine.Exec runs an input without a testing.T and returns a
    Result: the decoded history as Records, each with its Outcome, and
    the first Failure with its Phase. It shares one decoder with Run,
    Fuzz and Trace, so an input names the same sequence under each.
    NewRecordedOp records an op's drawn argument in its Record.

  - Int8, Int16, Int32, Int64, Uint8, Uint16, Uint32 and Uint64 are
    generators of fixed-width integers skewed toward the boundaries of
    fixed-width arithmetic: 0, ±1, MinInt, MaxInt and their inner
    neighbors, the bit width and its neighbors, and powers of two with
    their ±1 neighbors. In 1,000 draws from random bytes they produce
    both MinInt64 followed by -1 and a Uint64 shift count of 64. They
    are new functions reading their own bytes; no existing generator
    decodes differently.

  - Package history writes a Result's records as newline-delimited
    JSON for TLA+ trace validation — one event per record with a
    sequence number, op name, rendered args and outcome, then an end
    marker with the event count and per-op counts — and reads one
    back, rejecting a history that is truncated, has lost or
    reordered an event, or disagrees with its end marker.

  - faults.ShortWriteOp and (*faults.ReadWriter).ShortWrite inject
    partial writes: the prefix reaches the underlying writer and the
    caller sees the short count with an error. This finds torn records
    that dropped or failed writes cannot.

  - Package tlaplus checks a recorded execution against a TLA+
    specification, in pure Go, as a machine's reference. A Trace
    carries every state consistent with what the test observed, so a
    contract with more than one correct answer — the contents a
    write-ahead log may hold after a crash — is stated in the spec
    rather than hand-coded as a search over candidates. Spec.With sets
    a module's CONSTANTS from Go, as a TLC model does, and ModelValue
    stands for a TLC model value, so a spec written for TLC runs
    unchanged.
