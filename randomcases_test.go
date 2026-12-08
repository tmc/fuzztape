package fuzztape

import "testing"

// TestEarlyMixAndSpliceCadence verifies Mechanism 1:
//   - the first 4 random cases alternate all-ops (1, 3) and swarm (2, 4),
//   - spliceSpans is suppressed during the first 6 random cases so early
//     exploration does not spend 50% of cases on op-sequence duplicates,
//   - steady-state spliceSpans runs at ~1/3 cadence on simple stateful
//     machines (keeping <= 30% splice share) and ~1/2 on machines with
//     multi-choice cross-op sig spans.
func TestEarlyMixAndSpliceCadence(t *testing.T) {
	ops := []Op[*int]{
		{Name: "a", Apply: func(ft *T, _ *int) { _ = IntRange(0, 15)(ft.Tape) }},
		{Name: "b", Apply: func(ft *T, _ *int) { _ = IntRange(0, 15)(ft.Tape) }},
		{Name: "c", Apply: func(ft *T, _ *int) { _ = IntRange(0, 15)(ft.Tape) }},
		{Name: "d", Apply: func(*T, *int) {}},
	}
	m := Machine[*int]{
		MaxOps: 50,
		Init:   func(*T) *int { return new(int) },
		Ops:    ops,
	}

	s := newSearch(1, 200)
	s.maxOps = 50
	var first6Random, first6Swarm int
	var totalSplices int
	for i := range 60 {
		data := s.next()
		sw := swarmFor(s, ops)
		if i < 6 {
			if s.random {
				first6Random++
			}
			if sw != nil {
				first6Swarm++
			}
		}
		if !s.random {
			totalSplices++
		}
		log := &choiceLog{swarm: sw}
		m.exec1(data, nil, log)
		s.observe(data, log, nil)
	}

	if first6Random != 6 {
		t.Fatalf("first 6 cases: random=%d, want 6 (early spliceSpans should be suppressed)", first6Random)
	}
	if first6Swarm < 2 || first6Swarm > 4 {
		t.Fatalf("first 6 cases: swarm=%d, want 2..4 (balanced all-ops/swarm mix)", first6Swarm)
	}
	if totalSplices > 18 {
		t.Fatalf("60 cases: splices=%d (>30%%), want <= 18", totalSplices)
	}
}

// TestProgressAdaptiveSwarmShare verifies Mechanism 2 (and Guard #1):
//   - in the small-budget zone (randCount 5..12), swarm share stays ~40% so
//     tiny-budget all-ops-required machines retain ~60% all-ops coverage,
//   - after randCount > 12, swarm share ramps up to ~60% (~55%..68%).
func TestProgressAdaptiveSwarmShare(t *testing.T) {
	ops := []Op[*int]{
		{Name: "a", Apply: func(*T, *int) {}},
		{Name: "b", Apply: func(*T, *int) {}},
		{Name: "c", Apply: func(*T, *int) {}},
		{Name: "d", Apply: func(*T, *int) {}},
		{Name: "e", Apply: func(*T, *int) {}},
	}

	var earlySwarm, earlyTotal int
	for seed := int64(1); seed <= 50; seed++ {
		s := newSearch(seed, 200)
		s.maxOps = 50
		for range 12 {
			_ = s.next()
			sw := swarmFor(s, ops)
			if s.randCount >= 5 && s.randCount <= 12 {
				earlyTotal++
				if sw != nil {
					earlySwarm++
				}
			}
		}
	}
	earlyRate := float64(earlySwarm) / float64(earlyTotal)
	if earlyRate > 0.48 {
		t.Fatalf("early (randCount 5..12) swarm rate = %.3f, want <= 0.48 (Guard #1)", earlyRate)
	}

	var lateSwarm, lateTotal int
	s := newSearch(1, 500)
	s.maxOps = 50
	for range 300 {
		_ = s.next()
		sw := swarmFor(s, ops)
		if s.randCount > 12 {
			lateTotal++
			if sw != nil {
				lateSwarm++
			}
		}
	}
	lateRate := float64(lateSwarm) / float64(lateTotal)
	if lateRate < 0.55 || lateRate > 0.68 {
		t.Fatalf("late (randCount > 12) swarm rate = %.3f, want 0.55..0.68", lateRate)
	}
}
