package fuzztape

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// Health configures the checks [Machine.Run] makes once its random cases
// have all passed. Each check catches a machine that passes because it is
// testing almost nothing, and fails the run with the counts that show it.
// The zero value enables every check with its default threshold.
//
// The checks follow Hypothesis's health checks (hypothesis.HealthCheck:
// filter_too_much, data_too_large), adapted to a machine, where
// [T.Rejectf] abandons one op rather than the whole case. Run classifies
// each random case as exactly one of the kinds below. Under coverage
// guidance, a case the guide derived from an earlier input inherits its
// op selections and is not counted.
//
//   - overrun: the input ran out during Init or the first selected op,
//     or Init consumed all of it, so not even one op decoded from input
//     bytes rather than zero fill. The ops (or Init) draw more than a
//     random input holds.
//   - rejected: not overrun, and no op applied: every selected op called
//     [T.Rejectf], or no op's When held at the start.
//   - valid: everything else.
//
// A tape running out partway through a later op is not an overrun: that
// is how a sequence normally ends.
//
// Run stops early, failing with the same message, once the rejected or
// overrun ratio has failed: when no run of the remaining cases could
// bring it back under its limit, or when it is so far over the limit,
// after at least MinCases and 20 cases, that a machine within the limit
// would show it with probability under one in a million. A machine that
// rejects every case stops after about 40 cases, not after all of them.
//
// Seed inputs replayed from testdata/fuzz are not counted; they are
// chosen, not random. Nor are cases a -test.run pattern kept from
// running, so -test.run 'TestX/seed/' replays the seeds without the
// skipped cases failing the checks. [Machine.Fuzz] makes no health checks: its inputs
// run in worker processes with no point at which a whole run is seen.
type Health struct {
	// MaxRejected is the largest fraction of cases that may be rejected.
	// Zero means 0.5; a negative value disables the check.
	MaxRejected float64
	// MaxRejectedOps is the largest fraction of op selections, over all
	// cases, that may call [T.Rejectf]. Zero means 0.9; a negative value
	// disables the check. It catches what MaxRejected cannot: a case
	// that applies one op in ten is valid, but a run made of them spends
	// most of its input on ops that did nothing. A selected op's When
	// always held; a step at which no op's When held ends the case and
	// is counted by MaxRejected instead.
	MaxRejectedOps float64
	// MaxOverrun is the largest fraction of cases that may overrun.
	// Zero means 0.2; a negative value disables the check.
	MaxOverrun float64
	// AllowUnapplied names ops that may go a whole run without applying
	// once. Every other op must apply at least once, or the run fails
	// with its When, selection, and rejection counts. The single name
	// "*" allows every op.
	AllowUnapplied []string
	// MinCases is how many random cases a run needs before any check
	// is made; a shorter run logs that it skipped them. Zero means 20;
	// a negative value means no floor. A floor is needed by every check:
	// a single random case of a healthy machine can apply only one or
	// two ops, so even "every op applied" is noise below it.
	MinCases int
}

const (
	maxRejectedDefault    = 0.5
	maxOverrunDefault     = 0.2
	maxRejectedOpsDefault = 0.9
	minCasesDefault       = 20
)

// health accumulates per-op and per-case counts over the random cases of
// one [Machine.Run]. exec feeds it from the case running; Run closes each
// case with endCase. Cases run one at a time, so it needs no lock.
type health struct {
	names []string

	// Per op, summed over cases: the steps at which its When held, the
	// times it was selected, and the selections that applied or called
	// Rejectf.
	enabled, selected, applied, rejected []int

	// The case in progress.
	caseApplied int
	caseOverrun bool
	caseStuck   bool // no op enabled at the first step

	cases, overrun, rejectedCases, stuck int
	filtered                             int // cases -test.run kept from running; not in cases

	// stopped is the failure that ended the run early, if one did, after
	// cases of the planned random cases (see stop).
	stopped string
	planned int
}

func newHealth[S any](ops []Op[S]) *health {
	h := &health{
		names:    make([]string, len(ops)),
		enabled:  make([]int, len(ops)),
		selected: make([]int, len(ops)),
		applied:  make([]int, len(ops)),
		rejected: make([]int, len(ops)),
	}
	for i, op := range ops {
		h.names[i] = op.Name
		if h.names[i] == "" {
			h.names[i] = fmt.Sprintf("Op[%d]", i)
		}
	}
	return h
}

// endCase classifies the case just run and resets the per-case state.
func (h *health) endCase() {
	h.cases++
	switch {
	case h.caseOverrun:
		h.overrun++
	case h.caseApplied == 0:
		h.rejectedCases++
		if h.caseStuck {
			h.stuck++
		}
	}
	h.caseApplied, h.caseOverrun, h.caseStuck = 0, false, false
}

// summary is the one-line census Run logs whether or not a check fails.
func (c healthCounts) summary() string {
	return fmt.Sprintf("%d cases: %d valid, %d rejected (%d with no op enabled), %d overrun; ops: %d selected, %d rejected",
		c.Cases, c.Valid, c.Rejected, c.NoOpEnabled, c.Overrun, c.OpsSelected, c.OpsRejected)
}

// counts returns the census the summary prints.
func (h *health) counts() healthCounts {
	c := healthCounts{
		Cases:       h.cases,
		Valid:       h.cases - h.rejectedCases - h.overrun,
		Rejected:    h.rejectedCases,
		NoOpEnabled: h.stuck,
		Overrun:     h.overrun,
	}
	for i := range h.names {
		c.OpsSelected += h.selected[i]
		c.OpsRejected += h.rejected[i]
	}
	return c
}

// check returns one message per failed health check, in a fixed order.
func (h *health) check(cfg Health) (failures, notes []string) {
	ratio := func(n int) float64 { return float64(n) / float64(h.cases) }
	floor := cfg.MinCases
	if floor == 0 {
		floor = minCasesDefault
	}
	if floor > 0 && h.cases < floor {
		notes = append(notes, fmt.Sprintf("checks skipped: %d cases, fewer than MinCases %d", h.cases, floor))
		return nil, notes
	}
	if limit := orDefault(cfg.MaxRejected, maxRejectedDefault); limit >= 0 && ratio(h.rejectedCases) > limit {
		failures = append(failures, h.rejectedFailure(limit))
	}
	var sel, rej int
	for i := range h.names {
		sel += h.selected[i]
		rej += h.rejected[i]
	}
	if limit := orDefault(cfg.MaxRejectedOps, maxRejectedOpsDefault); limit >= 0 && sel > 0 && float64(rej)/float64(sel) > limit {
		failures = append(failures, fmt.Sprintf(
			"too many rejected ops: %d of %d selections (%.0f%%, limit %.0f%%) called Rejectf (Health.MaxRejectedOps)",
			rej, sel, 100*float64(rej)/float64(sel), 100*limit))
	}
	if limit := orDefault(cfg.MaxOverrun, maxOverrunDefault); limit >= 0 && ratio(h.overrun) > limit {
		failures = append(failures, h.overrunFailure(limit))
	}
	allowed := func(name string) bool {
		for _, a := range cfg.AllowUnapplied {
			if a == "*" || a == name {
				return true
			}
		}
		return false
	}
	var unapplied []string
	for i, name := range h.names {
		if h.applied[i] > 0 || allowed(name) {
			continue
		}
		var why string
		switch {
		case h.enabled[i] == 0:
			why = "When never held"
		case h.selected[i] == 0:
			why = fmt.Sprintf("enabled %d times, never selected", h.enabled[i])
		default:
			why = fmt.Sprintf("selected %d times, rejected every time", h.selected[i])
		}
		unapplied = append(unapplied, fmt.Sprintf("%s (%s)", name, why))
	}
	if len(unapplied) > 0 {
		failures = append(failures, fmt.Sprintf(
			"ops never applied in %d cases: %s (Health.AllowUnapplied)",
			h.cases, strings.Join(unapplied, "; ")))
	}
	return failures, notes
}

func (h *health) rejectedFailure(limit float64) string {
	return fmt.Sprintf(
		"too many rejected cases: %d of %d (%.0f%%, limit %.0f%%) applied no op; %d had no op whose When held, the rest rejected every op they selected (Health.MaxRejected)",
		h.rejectedCases, h.cases, 100*float64(h.rejectedCases)/float64(h.cases), 100*limit, h.stuck)
}

func (h *health) overrunFailure(limit float64) string {
	return fmt.Sprintf(
		"too many overrun cases: %d of %d (%.0f%%, limit %.0f%%) ran out of input during Init or the first op; the ops draw more than a 16-511 byte input holds (Health.MaxOverrun)",
		h.overrun, h.cases, 100*float64(h.overrun)/float64(h.cases), 100*limit)
}

// stopFalseAlarm bounds the probability that stop ends a run early whose
// cases are rejected, or overrun, at a true rate within the limit.
const stopFalseAlarm = 1e-6

// stop reports whether a run of iters random cases should end now, after
// h.cases of them, because a case-ratio check has failed already. If so it
// records the failure for report. A ratio has failed when either:
//
//   - its count exceeds the limit times iters, so no run of the remaining
//     cases can bring it back under; or
//   - its ratio so far exceeds the limit by enough that, were the cases
//     independent with a true rate at or under the limit, the chance of
//     seeing it at any point in the run is below stopFalseAlarm. By
//     Hoeffding's inequality a ratio over n cases exceeds a true rate p by
//     d with probability at most exp(-2nd²); the run stops when that is
//     under stopFalseAlarm/iters, which bounds the union over every case.
//     This is Hypothesis's early give-up on a test that filters too much,
//     with a bound in place of its fixed counts.
//
// It waits for MinCases cases, and for at least 20 whatever MinCases
// says: stopping earlier saves little and judges a ratio on a handful of
// cases. The op-level check and the unapplied-op check never stop a run:
// the number of op selections still to come is unknown, and an op may yet
// apply in a later case.
func (h *health) stop(cfg Health, iters int) bool {
	floor := max(cfg.MinCases, minCasesDefault)
	if h.cases < floor || h.cases >= iters {
		return false
	}
	failed := func(bad int, limit float64) bool {
		if limit < 0 {
			return false
		}
		if float64(bad) > limit*float64(iters) {
			return true
		}
		d := float64(bad)/float64(h.cases) - limit
		return d > 0 && 2*float64(h.cases)*d*d > math.Log(float64(iters)/stopFalseAlarm)
	}
	if limit := orDefault(cfg.MaxRejected, maxRejectedDefault); failed(h.rejectedCases, limit) {
		h.stopped = h.rejectedFailure(limit)
	} else if limit := orDefault(cfg.MaxOverrun, maxOverrunDefault); failed(h.overrun, limit) {
		h.stopped = h.overrunFailure(limit)
	}
	if h.stopped == "" {
		return false
	}
	h.planned = iters
	return true
}

// table renders the per-op counts for a failing run's log.
func (h *health) table() string {
	var b strings.Builder
	for i, name := range h.names {
		fmt.Fprintf(&b, "\n\t%-20s enabled %6d  selected %6d  applied %6d  rejected %6d",
			name, h.enabled[i], h.selected[i], h.applied[i], h.rejected[i])
	}
	return b.String()
}

// report logs the census and fails t for each failed check.
func (h *health) report(t *testing.T, cfg Health) {
	t.Helper()
	rec := newHealthRecord(t, h)
	defer func() { writeReport(t, rec) }()
	t.Logf("fuzztape: health: %s", rec.Summary)
	if h.filtered > 0 {
		t.Logf("fuzztape: health: %d cases not run (excluded by -test.run) and not counted", h.filtered)
	}
	if h.stopped != "" {
		t.Logf("fuzztape: health: stopped early, after %d of %d cases", h.cases, h.planned)
		t.Errorf("fuzztape: health: %s", h.stopped)
		rec.Failed, rec.Failures = true, []string{h.stopped}
		t.Logf("fuzztape: health: per-op counts:%s", h.table())
		return
	}
	failures, notes := h.check(cfg)
	rec.Notes = notes
	for _, n := range notes {
		t.Logf("fuzztape: health: %s", n)
	}
	if len(failures) == 0 {
		return
	}
	rec.Failed, rec.Failures = true, failures
	for _, f := range failures {
		t.Errorf("fuzztape: health: %s", f)
	}
	t.Logf("fuzztape: health: per-op counts:%s", h.table())
}

func orDefault(v, def float64) float64 {
	if v == 0 {
		return def
	}
	return v
}
