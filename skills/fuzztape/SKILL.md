---
name: fuzztape
description: Add fuzztape property and stateful model tests to a Go project and debug their failures. Use when asked to write a fuzztape test, property test, stateful machine test (fuzztape.Machine), deterministic concurrency test (fuzztape/sched with Machine.Bubble), fault-injection test (fuzztape/faults), regression test (fuzztape/repro), or when reproducing a -fuzztape.replay=ft1_... token.
---

# fuzztape

`fuzztape` (`github.com/tmc/fuzztape`, Go 1.26+) runs typed property tests (one operation) and stateful operation-sequence tests (`Machine`) against real Go code under `go test` and `go test -fuzz`. When a case fails, `Machine.Run` shrinks the op sequence, saves a corpus seed under `testdata/fuzz/`, and prints a stateless `-fuzztape.replay=ft1_...` command that replays that exact shrunk case in 1 run.

## Work in passes

Start small, prove the harness catches a real bug, and expand only after pass 1 works.

1. **Read the package first.** Inspect the target type, its invariants, and existing `*_test.go` conventions. List each invariant with its source (a doc, a comment, or your inference), and mark inferred ones for the owner to confirm before you encode them; an inferred invariant that is wrong turns correct behavior into a reported bug. Add the fuzztape test in the package's normal test suite (`go get github.com/tmc/fuzztape` if not already in `go.mod`).
2. **Pass 1 — minimal harness.** Pick one target, 2–3 ops, 1–2 invariants, `MaxOps: 12`–`20`, and `m.Run(t, 200)`.
3. **Run baseline.** Run `go test -v -run '^Test...$'`. If it already fails, you may have found a real bug: replay the printed `-fuzztape.replay=ft1_...` token to confirm and report it before fixing.
4. **Prove it can fail (mandatory).** Plant a small bug in the code under test (flip `<` to `<=`, drop a bounds check, skip an update) and re-run `go test -v -run '^Test...$'`. A green test you have never seen fail proves nothing.
5. **Replay the token.** Copy the printed `go test <pkg> -run '^Test...$' -fuzztape.replay=ft1_...` line and run it once to verify exact 1-case reproduction.
6. **Revert and clean up.** Revert the planted bug, delete the throwaway `testdata/fuzz/<Name>/fuzztape-*` file saved from the planted bug, and re-run `go test -v -run '^Test...$'` to confirm green.
7. **Stop and report.** Report the test file, ops, invariants, the planted bug caught, the replay command you ran, and the passing baseline.
8. **Later passes (when asked or hunting deeper bugs).** Add one thing per pass: edge ops, error paths, `Bubble: true` + `sched.Scheduler` for concurrency, `faults` for I/O errors, `FuzzXxx(f *testing.F) { m.Fuzz(f) }`, or coverage-guided runs via `fuzztape test`.

## Pick the layer

| What you are testing | Use | Notes |
|---|---|---|
| Single example, validation, sequential CRUD | Standard `go test` | No fuzztape needed |
| Rule over **single inputs** (parsers, codecs, round-trips, pure functions) | `Machine.Run` with `MaxOps: 1` | Use a 1-op `Machine` |
| **Stateful sequences** against real Go code (caches, queues, ledgers, state machines) | `fuzztape.Machine[S]` (`m.Run(t, iters)` + optional `m.Fuzz(f)`) | Start here for stateful code |
| **Concurrency races**, interleavings, virtual time, goroutine leaks | `fuzztape/sched` + `Machine.Bubble: true` (`testing/synctest`) | Requires `Yield` points; run `-race` outside `sched` too |
| **Stream faults** (errors, drops, short writes) | `fuzztape/faults` (`ReadWriter`, `SleepOp`) | Faults shrink alongside regular ops |
| **Standalone regression test** for a found failure | `fuzztape/repro` (`Source`, `File`, `WriteFile`) | Emits `gofmt`'d Go calling `Machine.Replay` |

Other subpackages in `github.com/tmc/fuzztape`: `budget` (allocation/resource ledgers), `linear` (linearizability checking), `model` (reference-model comparison), `history`/`tlaplus` (NDJSON traces), `stats` (op counts), `corpus`, `splice`.

## Minimal `Machine` template

`Machine[S]` is a struct literal (there is no `NewMachine` constructor). Generators live in package `fuzztape` (`IntRange`, `StringASCII`, `StringUTF8`, `SliceOf`, `OneOf`, `Weighted`, `Const`, `Map`, `Duration`). For Go 1.26 compatibility, call generators as `g(t.Tape)` and use free functions `fuzztape.Pick`, `fuzztape.OneOf`, `fuzztape.Map` (Go 1.27+ also adds `t.Draw`, `t.Pick`, `t.OneOf`).

```go
package ledger

import (
	"fmt"
	"testing"

	"github.com/tmc/fuzztape"
)

type harness struct {
	acct      *Account
	deposited int
	withdrawn int
}

var accountMachine = fuzztape.Machine[*harness]{
	Name:   "FuzzAccount", // shares testdata/fuzz/FuzzAccount with FuzzAccount; omit to use test name
	MaxOps: 16,
	Init: func(t *fuzztape.T) *harness {
		return &harness{acct: NewAccount()}
	},
	Ops: []fuzztape.Op[*harness]{
		// NewRecordedOp draws with a Gen and records the rendered arg in failure logs.
		fuzztape.NewRecordedOp(
			"deposit",
			fuzztape.IntRange(1, 10),
			func(n int) string { return fmt.Sprint(n) },
			func(t *fuzztape.T, h *harness, n int) {
				h.acct.Deposit(n)
				h.deposited += n
			},
		),
		// NewOp draws with a Gen without recording rendered args.
		fuzztape.NewOp(
			"withdraw",
			fuzztape.IntRange(1, 10),
			func(t *fuzztape.T, h *harness, n int) {
				if h.acct.Withdraw(n) {
					h.withdrawn += n
				}
			},
		),
		// Plain Op struct supports When preconditions and direct Tape methods (t.IntN, t.Byte, t.Bool).
		{
			Name: "reset",
			When: func(h *harness) bool { return h.acct.Balance() > 0 },
			Apply: func(t *fuzztape.T, h *harness) {
				h.withdrawn += h.acct.Balance()
				h.acct.Reset()
			},
		},
	},
	Check: func(t *fuzztape.T, h *harness) {
		want := h.deposited - h.withdrawn
		if got := h.acct.Balance(); got != want {
			t.Fatalf("balance = %d, want %d", got, want)
		}
		if h.acct.Balance() < 0 {
			t.Fatalf("negative balance: %d", h.acct.Balance())
		}
	},
}

func TestAccountMachine(t *testing.T) { accountMachine.Run(t, 200) }
func FuzzAccount(f *testing.F)        { accountMachine.Fuzz(f) }
```

Useful helpers on `fuzztape` and `*fuzztape.T`:
- `fuzztape.OpOver(name, candidates, apply)` — enables an op only when `candidates(s)` is non-empty and picks one element from the tape.
- `op.WithWeight(n)` — sets relative op frequency (especially handy for `sched.StepOp` / `faults.*Op`).
- `t.RecordArgs(args)` — records dynamic argument text for plain `Op` / `OpOver` ops.
- `t.Rejectf(format, args...)` — abandons an op that turned out inapplicable after drawing (prefer `Op.When` when applicability is known before drawing).
- `t.Cleanup(fn)` — runs at the end of each input sequence (and inside the `synctest` bubble when `Bubble: true`, before the goroutine-leak exit check).
- `t.Target(score, label)` — guides subsequent cases toward higher numeric scores (e.g. queue depth, retry count).

## Reading failures and replaying

When `Machine.Run` finds a failure, it shrinks the input, prints the shrunk op sequence first, prints a self-contained replay command, and saves the corpus file:

```text
fuzztape: shrunk 7 ops -> 2 ops
fuzztape: op sequence (2 ops):
	deposit(5)
	withdraw
fuzztape: replay: go test example.com/account -run '^TestAccountMachine$' -fuzztape.replay=ft1_...
fuzztape: shrunk failing input to 4 bytes: ...
fuzztape: saved failing input to testdata/fuzz/FuzzAccount/fuzztape-a1b2c3d4e5f6789
fuzztape: draws (2 ops, ...):
	...
```

### Flags and workflow

- **Exact 1-case replay (zero search, zero shrinking):**
  ```sh
  go test -v example.com/account -run '^TestAccountMachine$' -fuzztape.replay=ft1_...
  ```
- **Rerun the search with a seed:**
  - `-fuzztape.seed=<int>` pins the PRNG seed printed on the `fuzztape: seed ...` line.
  - `-fuzztape.seed=name` derives a deterministic seed from the test name (useful for CI gates).
  - `-fuzztape.seed=random` (default) draws a fresh seed per run.
  - Outside `go test`, every flag is an environment variable instead: `FUZZTAPE_SEED`, `FUZZTAPE_REPLAY`, `FUZZTAPE_FAILURES`, `FUZZTAPE_SUBTESTS`, `FUZZTAPE_SHRINK`, `FUZZTAPE_REPORT`.
- **Other flags:**
  - `-fuzztape.failures=all` keeps searching after the first failure and reports each distinct failure kind (default `first` stops on the first failure).
  - `-fuzztape.shrink=bytes` shrinks with the byte passes alone, an escape hatch when the default choice shrinker does badly.
  - `-fuzztape.report=FILE` (absolute path for several packages) appends one JSON line per failure, replay verdict and health check; read it instead of parsing the log.
  - `-fuzztape.subtests` runs every random case in its own `caseNNNN` subtest (also enabled automatically when `-run` contains `/`).
  - `go test -short` scales `iters > 50` down to a fifth (at least 20 or `Health.MinCases`) while still replaying every saved seed.
  - Case count is controlled in Go via `m.Run(t, iters)` (`iters <= 0` defaults to `100`); there is no `-fuzztape.cases` flag.
- **Saved corpus seeds:** `Machine.Run` auto-saves shrunk failing inputs to `testdata/fuzz/<Name>/fuzztape-<hash>` (using `Machine.Name`, or the escaped test name if `Name` is empty) and replays all files in that directory before random cases.
  - For a **planted bug**: delete the saved `fuzztape-*` file after reverting the bug.
  - For a **real bug**: keep the saved seed (or generate a standalone test with `fuzztape/repro`) so `go test` guards against regression permanently.

## Concurrency with `sched` and `Bubble`

For concurrency bugs, set `Bubble: true` on `Machine` and drive a `*sched.Scheduler` created in `Init` via `sched.New(t)`:
- Start concurrent workers with `sc.Go(name, fn)` and insert `sc.Yield()` / `sc.YieldAt(op)` at interleaving points.
- Add `sched.StepOp("step", getSched)` (and optionally `sched.SettleOp("settle", getSched)`) to `Machine.Ops`.
- Stop any goroutine started in `Init` via `t.Cleanup(...)` so the `synctest` bubble's exit check does not flag an intentional background worker as a leak.
- **Complement with `-race`:** `sched.Scheduler` serializes goroutines through channels/mutexes, so `-race` sees a synchronized program under `sched`. Always run concurrent code under `go test -race` outside `sched` as well.

## Common traps to avoid

- **Don't build a shadow model that duplicates SUT logic.** If you re-implement the algorithm in the test, you risk duplicating the bug. Prefer observable invariants, conservation laws, idempotence/round-trip properties, and post-conditions on replies.
- **Don't trust a green run you haven't seen fail.** Always verify with a planted bug, replay its `ft1_` token, then revert the bug and remove its temporary `testdata/fuzz/.../fuzztape-*` file.
- **Keep input ranges small.** Use `IntRange(0, 10)`, 2–4 distinct keys, and short slices so boundary collisions and state reuse happen frequently.
- **Never draw from the tape inside `Check`.** Draws in `Check` shift how the rest of the input decodes and break shrinking.
- **Use `*fuzztape.T`, not `*testing.T`, inside `Init`/`Apply`/`Check`.** Calling `FailNow`/`SkipNow` on the outer `*testing.T` aborts the whole `Run`. From spawned goroutines, report failures with `t.Errorf` rather than `t.Fatalf`.
- **Respect `Machine.Health` checks.** `Machine.Run` fails if an op never applied or if too many cases rejected/overran. Use `Op.When` / `OpOver` instead of drawing and calling `t.Rejectf`.
- **Don't reorder `Machine.Ops` casually.** Op slice order is part of the corpus encoding; append new ops to the end; that keeps most saved seeds decoding the same, though not all.
