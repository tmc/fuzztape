package fuzztape

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestSwarmOpSubsetting verifies that generation-time swarm testing:
//  1. omits at least one op in a substantial fraction of stateful cases,
//  2. preserves a healthy share of all-ops cases, and
//  3. produces ordinary []byte tapes that Machine.Exec replays identically
//     with no wire-format change.
func TestSwarmOpSubsetting(t *testing.T) {
	m := Machine[*int]{
		MaxOps: 50,
		Init:   func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			{Name: "inc", Apply: func(_ *T, n *int) { *n++ }},
			{Name: "tick", Apply: func(_ *T, n *int) { *n += 2 }},
			{Name: "reset", Apply: func(_ *T, n *int) { *n = 0 }},
			{Name: "clear", Apply: func(_ *T, n *int) { *n = 0 }},
		},
	}

	const cases = 80
	s := newSearch(42, cases)
	s.maxOps = m.MaxOps

	anyAbsent := 0
	allPresent := 0
	hunt(s, cases, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
		log := &choiceLog{swarm: swarmFor(s, m.Ops)}
		r := m.exec1(data, nil, log)
		if r.Failure != nil {
			t.Fatalf("unexpected failure: %v", r.Failure)
		}
		// Verify byte-for-byte replay through Machine.Exec (no swarm attached).
		replay := m.Exec(data)
		if len(replay.Records) != len(r.Records) {
			t.Fatalf("replay op count = %d, want %d", len(replay.Records), len(r.Records))
		}
		for i := range r.Records {
			if replay.Records[i].Name != r.Records[i].Name {
				t.Fatalf("replay op[%d] = %q, want %q", i, replay.Records[i].Name, r.Records[i].Name)
			}
		}

		if s.random && len(r.Records) >= 20 {
			seen := make(map[string]bool, 4)
			for _, rec := range r.Records {
				seen[rec.Name] = true
			}
			if len(seen) < len(m.Ops) {
				anyAbsent++
			} else {
				allPresent++
			}
		}
		return r.targets, log, true, true
	})

	total := anyAbsent + allPresent
	t.Logf("random long cases=%d: anyOpAbsent=%d (%.1f%%), allOpsPresent=%d (%.1f%%)",
		total, anyAbsent, 100*float64(anyAbsent)/float64(max(total, 1)),
		allPresent, 100*float64(allPresent)/float64(max(total, 1)))
	if total < 20 {
		t.Fatalf("too few long random cases: %d", total)
	}
	// Under uniform 4-op selection over >=20 steps, P(any absent) < 1.3%.
	// Swarm testing must push this well above 20%.
	if anyAbsent*5 < total {
		t.Errorf("anyOpAbsent = %d/%d; want >= 20%% (swarm op subsetting not active)", anyAbsent, total)
	}
	// Keep a healthy share of all-ops cases so bugs requiring all ops still fire.
	if allPresent*10 < total {
		t.Errorf("allOpsPresent = %d/%d; want >= 10%%", allPresent, total)
	}
}

// TestSwarmHealthChecks verifies that Health's "ops never applied" check
// passes for a healthy multi-op machine under swarm testing and still catches
// an op that never applies over a whole Run.
func TestSwarmHealthChecks(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chdir(origWD) }()

		m := Machine[*int]{
			Name:   "test_swarm_health_ok",
			MaxOps: 30,
			Init:   func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "a", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "b", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "c", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "d", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "e", Apply: func(_ *T, n *int) { *n++ }},
			},
		}
		m.Run(t, 40)
	})

	t.Run("unapplied_still_caught", func(t *testing.T) {
		m := Machine[*int]{
			MaxOps: 30,
			Init:   func(*T) *int { return new(int) },
			Ops: []Op[*int]{
				{Name: "a", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "b", Apply: func(_ *T, n *int) { *n++ }},
				{Name: "dead", When: func(*int) bool { return false }, Apply: func(_ *T, n *int) { *n++ }},
				{Name: "always_reject", Apply: func(ft *T, _ *int) { ft.Rejectf("nope") }},
			},
		}
		const cases = 40
		s := newSearch(7, cases)
		s.maxOps = m.MaxOps
		h := newHealth(m.Ops)
		hunt(s, cases, func(_ int, data []byte) (map[string]float64, *choiceLog, bool, bool) {
			log := &choiceLog{swarm: swarmFor(s, m.Ops)}
			r := m.execute(data, nil, h, log, "case")
			h.endCase()
			if r.Failure != nil {
				t.Fatalf("unexpected failure: %v", r.Failure)
			}
			return r.targets, log, true, true
		})
		failures, _ := h.check(Health{})
		joined := strings.Join(failures, "\n")
		if !strings.Contains(joined, "ops never applied") ||
			!strings.Contains(joined, "dead") ||
			!strings.Contains(joined, "always_reject") {
			t.Fatalf("Health.check = %q; want ops never applied mentioning dead and always_reject", joined)
		}
		// Ensure the live ops did apply.
		if h.applied[0] == 0 || h.applied[1] == 0 {
			t.Fatalf("live ops applied = %v; want both > 0", h.applied[:2])
		}
	})
}

// TestSwarmFindsDestructiveOpBug verifies that swarm testing reliably solves
// a bug blocked by destructive ops (like reset/clear) without needing Target.
func TestSwarmFindsDestructiveOpBug(t *testing.T) {
	m := Machine[*int]{
		MaxOps: 50,
		Init:   func(*T) *int { return new(int) },
		Ops: []Op[*int]{
			{Name: "inc", Apply: func(_ *T, n *int) { *n++ }},
			{Name: "reset1", Apply: func(_ *T, n *int) { *n = 0 }},
			{Name: "reset2", Apply: func(_ *T, n *int) { *n = 0 }},
			{Name: "noop", Apply: func(_ *T, _ *int) {}},
		},
		Check: func(ft *T, n *int) {
			if *n >= 15 {
				ft.Fatalf("counter reached %d", *n)
			}
		},
	}
	found := 0
	var counts []int
	for seed := int64(1); seed <= 10; seed++ {
		if n := casesToFailure(m, seed, 200); n > 0 {
			found++
			counts = append(counts, n)
		}
	}
	slices.Sort(counts)
	t.Logf("destructive-op bug: found %d/10 seeds in 200 cases, counts=%v", found, counts)
	if found < 8 {
		t.Fatalf("found %d/10 seeds; want >= 8", found)
	}
}
