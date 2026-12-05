package fuzztape

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// hstate is the state of the health-check machines. flagged marks a case
// that the machine's counter chose to degrade.
type hstate struct {
	flagged bool
	n       int
}

// healthMachine returns the machine and case count for one health test.
// Which cases misbehave is decided by a counter in Init, not by the
// tape, so a run of 20 cases degrades exactly the cases asked for and
// each ratio sits a known distance from its threshold.
func healthMachine(name string) (Machine[*hstate], int) {
	k := 0
	// every returns an Init that flags the cases whose index mod 10 is
	// below tenths, and runs pre on each flagged case.
	every := func(tenths int, pre func(t *T)) func(t *T) *hstate {
		return func(t *T) *hstate {
			s := &hstate{flagged: k%10 < tenths}
			k++
			if s.flagged && pre != nil {
				pre(t)
			}
			return s
		}
	}
	inc := Op[*hstate]{Name: "inc", Apply: func(t *T, s *hstate) {
		if s.flagged {
			t.Rejectf("flagged")
		}
		s.n++
	}}
	gatedInc := Op[*hstate]{Name: "inc", When: func(s *hstate) bool { return !s.flagged },
		Apply: func(t *T, s *hstate) { s.n++ }}
	// drain reads one byte past the end of the input.
	drain := func(t *T) {
		for range t.Len() + 1 {
			t.Byte()
		}
	}
	firstOpDrain := Op[*hstate]{Name: "inc", Apply: func(t *T, s *hstate) {
		if s.flagged && s.n == 0 {
			drain(t)
		}
		s.n++
	}}
	plain := Op[*hstate]{Name: "inc", Apply: func(t *T, s *hstate) { s.n++ }}

	// rejectEvery returns an op that applies on every nth selection and
	// rejects the rest, spread evenly so that no case goes long without
	// applying one and only the op-level ratio moves.
	sel := 0
	rejectEvery := func(n int) Op[*hstate] {
		return Op[*hstate]{Name: "inc", Apply: func(t *T, s *hstate) {
			sel++
			if sel%n != 0 {
				t.Rejectf("not this time")
			}
			s.n++
		}}
	}

	switch name {
	case "steered-counted":
		// Check reports a score, so after the first quarter of the run
		// three cases in four are mutants of the best input, not fresh
		// random ones. Each must still be one case of the census.
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain},
			Check: func(t *T, s *hstate) { t.Target(float64(s.n), "n") }}, 40
	case "ops-fire-limit":
		// 7 of 8 rejected (87.5%) against a limit of 80%.
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{rejectEvery(8)},
			Health: Health{MaxRejectedOps: 0.8}}, 20
	case "ops-quiet":
		// 87.5% under the default 90%.
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{rejectEvery(8)}}, 20
	case "ops-fire-default":
		// 19 of 20 rejected (95%) against the default 90%.
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{rejectEvery(20)},
			Health: Health{MaxRejected: -1}}, 20
	case "ops-off":
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{rejectEvery(20)},
			Health: Health{MaxRejected: -1, MaxRejectedOps: -1}}, 20
	case "rejected-fire":
		return Machine[*hstate]{Init: every(6, nil), Ops: []Op[*hstate]{inc}}, 20
	case "rejected-quiet":
		return Machine[*hstate]{Init: every(4, nil), Ops: []Op[*hstate]{inc}}, 20
	case "rejected-off":
		return Machine[*hstate]{Init: every(6, nil), Ops: []Op[*hstate]{inc},
			Health: Health{MaxRejected: -1}}, 20
	case "stuck-fire":
		return Machine[*hstate]{Init: every(6, nil), Ops: []Op[*hstate]{gatedInc}}, 20
	case "floor-quiet":
		return Machine[*hstate]{Init: every(6, nil), Ops: []Op[*hstate]{inc}}, 10
	case "floor-off":
		return Machine[*hstate]{Init: every(6, nil), Ops: []Op[*hstate]{inc},
			Health: Health{MinCases: -1}}, 10
	case "overrun-init-fire":
		return Machine[*hstate]{Init: every(3, drain), Ops: []Op[*hstate]{plain}}, 20
	case "overrun-init-exact-fire":
		// Init reads exactly the whole input: no read runs past the
		// end, but no op is left anything to decode.
		exact := func(t *T) {
			for range t.Len() {
				t.Byte()
			}
		}
		return Machine[*hstate]{Init: every(3, exact), Ops: []Op[*hstate]{plain}}, 20
	case "overrun-op-fire":
		return Machine[*hstate]{Init: every(3, nil), Ops: []Op[*hstate]{firstOpDrain}}, 20
	case "overrun-quiet":
		return Machine[*hstate]{Init: every(2, drain), Ops: []Op[*hstate]{plain}}, 20
	case "overrun-off":
		return Machine[*hstate]{Init: every(3, drain), Ops: []Op[*hstate]{plain},
			Health: Health{MaxOverrun: -1}}, 20
	case "unapplied-when":
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain,
			{Name: "gated", When: func(*hstate) bool { return false }, Apply: func(*T, *hstate) {}}}}, 20
	case "unapplied-rejected":
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain,
			{Name: "full", Apply: func(t *T, _ *hstate) { t.Rejectf("full") }}}}, 20
	case "unapplied-unselected":
		// rare owns only selector value 1<<39 of 1<<40+1, which none of
		// IntN's boundary values (0, 1, n-1, 1<<40) lands on.
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain.WithWeight(1 << 39),
			{Name: "rare", Apply: func(*T, *hstate) {}}, plain.WithWeight(1 << 39)}}, 20
	case "unapplied-floor-quiet":
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain,
			{Name: "gated", When: func(*hstate) bool { return false }, Apply: func(*T, *hstate) {}}}}, 10
	case "stop-limit":
		// Every case rejected: past half of 40 the run cannot pass.
		return Machine[*hstate]{Init: every(10, nil), Ops: []Op[*hstate]{inc}}, 40
	case "stop-bound":
		// Every case rejected, in a run long enough that the
		// statistical bound fires well before half of it.
		return Machine[*hstate]{Init: every(10, nil), Ops: []Op[*hstate]{inc}}, 1000
	case "stop-overrun":
		return Machine[*hstate]{Init: every(10, drain), Ops: []Op[*hstate]{plain}}, 100
	case "stop-floor":
		return Machine[*hstate]{Init: every(10, nil), Ops: []Op[*hstate]{inc},
			Health: Health{MinCases: 60}}, 1000
	case "stop-no-floor":
		// MinCases -1 still waits for 20 cases before stopping early.
		return Machine[*hstate]{Init: every(10, nil), Ops: []Op[*hstate]{inc},
			Health: Health{MinCases: -1}}, 1000
	case "stop-quiet":
		// 40% rejected: under the limit, so the run goes the distance.
		return Machine[*hstate]{Init: every(4, nil), Ops: []Op[*hstate]{inc}}, 1000
	case "stop-off":
		return Machine[*hstate]{Init: every(10, nil), Ops: []Op[*hstate]{inc},
			Health: Health{MaxRejected: -1, MaxRejectedOps: -1, AllowUnapplied: []string{"*"}}}, 100
	case "plain":
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain}}, 20
	case "unapplied-allowed":
		return Machine[*hstate]{Init: every(0, nil), Ops: []Op[*hstate]{plain,
			{Name: "gated", When: func(*hstate) bool { return false }, Apply: func(*T, *hstate) {}}},
			Health: Health{AllowUnapplied: []string{"gated"}}}, 20
	}
	panic("unknown health machine " + name)
}

// TestHealth runs each health machine in a child process, so that a run
// the checks fail does not fail this test, and asserts on the verdict
// and on the counts the child logged. A quiet case asserts its census
// too: a check that was never evaluated would also stay quiet.
func TestHealth(t *testing.T) {
	if name := os.Getenv("FUZZTAPE_HEALTH"); os.Getenv("FUZZTAPE_CANARY") == "1" && name != "" {
		m, iters := healthMachine(name)
		m.Run(t, iters)
		return
	}
	tests := []struct {
		name  string
		fail  bool
		wants []string
	}{
		{"rejected-fire", true, []string{"too many rejected cases: 12 of 20 (60%, limit 50%)", "0 had no op whose When held"}},
		{"rejected-quiet", false, []string{"20 cases: 12 valid, 8 rejected (0 with no op enabled), 0 overrun"}},
		{"rejected-off", false, []string{"20 cases: 8 valid, 12 rejected"}},
		{"stuck-fire", true, []string{"too many rejected cases: 12 of 20", "12 had no op whose When held"}},
		{"floor-quiet", false, []string{"10 cases: 4 valid, 6 rejected", "checks skipped: 10 cases, fewer than MinCases 20"}},
		{"unapplied-floor-quiet", false, []string{"10 cases: 10 valid", "checks skipped: 10 cases, fewer than MinCases 20"}},
		{"floor-off", true, []string{"too many rejected cases: 6 of 10"}},
		{"overrun-init-fire", true, []string{"too many overrun cases: 6 of 20 (30%, limit 20%)"}},
		{"overrun-init-exact-fire", true, []string{"too many overrun cases: 6 of 20 (30%, limit 20%)"}},
		{"overrun-op-fire", true, []string{"too many overrun cases: 6 of 20 (30%, limit 20%)"}},
		{"overrun-quiet", false, []string{"20 cases: 16 valid, 0 rejected (0 with no op enabled), 4 overrun"}},
		{"overrun-off", false, []string{"20 cases: 14 valid, 0 rejected (0 with no op enabled), 6 overrun"}},
		{"unapplied-when", true, []string{"ops never applied in 20 cases: gated (When never held)", "gated "}},
		{"unapplied-rejected", true, []string{"ops never applied in 20 cases: full (selected", "times, rejected every time)"}},
		{"unapplied-unselected", true, []string{"ops never applied in 20 cases: rare (enabled", "times, never selected)"}},
		{"steered-counted", false, []string{"fuzztape: target max \"n\"=", "fuzztape: health: 40 cases: 40 valid"}},
		{"ops-fire-limit", true, []string{"too many rejected ops:", "limit 80%) called Rejectf"}},
		{"ops-quiet", false, []string{"fuzztape: health: 20 cases:"}},
		{"ops-fire-default", true, []string{"too many rejected ops:", "limit 90%) called Rejectf"}},
		{"ops-off", false, []string{"fuzztape: health: 20 cases:"}},
		{"unapplied-allowed", false, []string{"20 cases: 20 valid"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, err := runChildEnv(t, "^TestHealth$", "FUZZTAPE_HEALTH="+tt.name)
			if failed := err != nil; failed != tt.fail {
				t.Fatalf("child failed = %v, want %v; output:\n%s", failed, tt.fail, out)
			}
			flagged := strings.Contains(out, "fuzztape: health: too many") ||
				strings.Contains(out, "fuzztape: health: ops never applied")
			if flagged != tt.fail {
				t.Errorf("health failure reported = %v, want %v; output:\n%s", flagged, tt.fail, out)
			}
			// A health failure is a verdict on the run, not on an input:
			// there is nothing to shrink or save.
			if strings.Contains(out, "shrunk failing input") || strings.Contains(out, "failing input, not shrunk") {
				t.Errorf("health failure shrank an input; output:\n%s", out)
			}
			wantAll(t, out, tt.wants...)
		})
	}
}

// TestHealthStopsEarly checks that a run whose case ratio has failed
// stops before its last case and reports that check alone, and that a
// run under its limits, or with the check disabled, runs every case.
func TestHealthStopsEarly(t *testing.T) {
	tests := []struct {
		name  string
		fail  bool
		wants []string
	}{
		// 21 of 40 rejected: over half of 40 whatever the rest do.
		{"stop-limit", true, []string{
			"stopped early, after 21 of 40 cases",
			"too many rejected cases: 21 of 21 (100%, limit 50%)"}},
		// 2n(1-0.5)² > ln(1000/1e-6) first holds at n = 42.
		{"stop-bound", true, []string{
			"stopped early, after 42 of 1000 cases",
			"too many rejected cases: 42 of 42 (100%, limit 50%)"}},
		// 2n(1-0.2)² > ln(100/1e-6) holds from n = 15; the floor is 20.
		{"stop-overrun", true, []string{
			"stopped early, after 20 of 100 cases",
			"too many overrun cases: 20 of 20 (100%, limit 20%)"}},
		{"stop-floor", true, []string{"stopped early, after 60 of 1000 cases"}},
		{"stop-no-floor", true, []string{"stopped early, after 42 of 1000 cases"}},
		{"stop-quiet", false, []string{"health: 1000 cases: 600 valid, 400 rejected"}},
		{"stop-off", false, []string{"health: 100 cases: 0 valid, 100 rejected"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, err := runChildEnv(t, "^TestHealth$", "FUZZTAPE_HEALTH="+tt.name)
			if failed := err != nil; failed != tt.fail {
				t.Fatalf("child failed = %v, want %v; output:\n%s", failed, tt.fail, out)
			}
			wantAll(t, out, tt.wants...)
			if stopped := strings.Contains(out, "stopped early"); stopped != tt.fail {
				t.Errorf("stopped early = %v, want %v; output:\n%s", stopped, tt.fail, out)
			}
			// The census and the stop line agree, and no check
			// other than the one that stopped the run is reported.
			if tt.fail && strings.Count(out, "fuzztape: health: too many")+strings.Count(out, "ops never applied") != 1 {
				t.Errorf("want exactly one health failure; output:\n%s", out)
			}
		})
	}
}

// TestHealthFiltered runs a healthy machine with -test.run selecting
// some of its cases or none of them. The cases left out never ran, and
// counting them as cases that applied no op would fail the run.
func TestHealthFiltered(t *testing.T) {
	tests := []struct {
		run   string
		wants []string
	}{
		{"^TestHealth$/^case0001$", []string{
			"fuzztape: health: 1 cases: 1 valid, 0 rejected",
			"19 cases not run (excluded by -test.run) and not counted",
			"checks skipped: 1 cases, fewer than MinCases 20"}},
		{"^TestHealth$/^seed/", []string{
			"fuzztape: health: 0 cases: 0 valid, 0 rejected",
			"20 cases not run (excluded by -test.run) and not counted"}},
	}
	for _, tt := range tests {
		t.Run(tt.run, func(t *testing.T) {
			t.Parallel()
			out, err := runChildEnv(t, tt.run, "FUZZTAPE_HEALTH=plain")
			if err != nil {
				t.Fatalf("child failed: %v; output:\n%s", err, out)
			}
			wantAll(t, out, tt.wants...)
		})
	}
}

// runChildEnv is runChild with extra environment for the child.
func runChildEnv(t *testing.T, run string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", run, "-test.v")
	cmd.Env = append(append(os.Environ(), "FUZZTAPE_CANARY=1"), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
