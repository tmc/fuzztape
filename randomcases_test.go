package fuzztape

import (
	"fmt"
	"testing"
)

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

// TestWideIntGenBias verifies Mechanism 3 (and Guard #2):
//   - fresh random cases in Machine.Run cluster wide IntN(n > 256) draws toward
//     small magnitudes ([1..255], [0..2047]) without changing Tape.IntN decoding,
//   - every generated tape replays identically through Machine.Exec (zero bias).
func TestWideIntGenBias(t *testing.T) {
	var lastVals []int
	m := Machine[*struct{}]{
		MaxOps: 1,
		Init:   func(*T) *struct{} { return &struct{}{} },
		Ops: []Op[*struct{}]{
			{Name: "draw", Apply: func(ft *T, _ *struct{}) {
				lastVals = lastVals[:0]
				for range 6 {
					lastVals = append(lastVals, IntRange(0, 65535)(ft.Tape))
				}
			}},
		},
	}

	s := newSearch(7, 200)
	s.maxOps = 1
	var total, le2047, nonZeroLe255 int
	for range 200 {
		data := s.next()
		log := &choiceLog{bias: biasFor(s)}
		m.exec1(data, nil, log)
		genVals := append([]int(nil), lastVals...)

		// Verify exact replay via Machine.Exec with no genBias.
		m.Exec(data)
		if len(lastVals) != len(genVals) {
			t.Fatalf("replay len=%d, want %d", len(lastVals), len(genVals))
		}
		for i := range genVals {
			if lastVals[i] != genVals[i] {
				t.Fatalf("replay val[%d]=%d, want %d (wire format mismatch)", i, lastVals[i], genVals[i])
			}
			total++
			if genVals[i] <= 2047 {
				le2047++
			}
			if genVals[i] >= 1 && genVals[i] <= 255 {
				nonZeroLe255++
			}
		}
		s.observe(data, log, nil)
	}

	le2047Rate := float64(le2047) / float64(total)
	nz255Rate := float64(nonZeroLe255) / float64(total)
	if le2047Rate < 0.25 {
		t.Fatalf("wide IntN(65536) le2047 rate = %.3f, want >= 0.25", le2047Rate)
	}
	if nz255Rate < 0.05 {
		t.Fatalf("wide IntN(65536) [1..255] rate = %.3f, want >= 0.05", nz255Rate)
	}
}

// TestLowEntropyGenBias verifies Mechanism 4:
//   - fresh random cases in Machine.Run emit low-entropy / single-character
//     tokens (>= 4%) both for composite IntN(16) tokens and StringASCII,
//   - every generated tape replays identically through Machine.Exec (zero bias).
func TestLowEntropyGenBias(t *testing.T) {
	const alpha = "abcdefgh01234567"
	var lastToks []string
	m := Machine[*struct{}]{
		MaxOps: 20,
		Init:   func(*T) *struct{} { return &struct{}{} },
		Ops: []Op[*struct{}]{
			{Name: "tok", Apply: func(ft *T, _ *struct{}) {
				g := IntRange(0, len(alpha)-1)
				b := [4]byte{alpha[g(ft.Tape)], alpha[g(ft.Tape)], alpha[g(ft.Tape)], alpha[g(ft.Tape)]}
				lastToks = append(lastToks, string(b[:]))
			}},
		},
	}

	s := newSearch(11, 100)
	s.maxOps = 20
	var totalTok, singleChar int
	for range 100 {
		data := s.next()
		lastToks = lastToks[:0]
		log := &choiceLog{bias: biasFor(s)}
		m.exec1(data, nil, log)
		genToks := append([]string(nil), lastToks...)

		lastToks = lastToks[:0]
		m.Exec(data)
		if len(lastToks) != len(genToks) {
			t.Fatalf("replay tok len=%d, want %d", len(lastToks), len(genToks))
		}
		for i, tok := range genToks {
			if lastToks[i] != tok {
				t.Fatalf("replay tok[%d]=%q, want %q", i, lastToks[i], tok)
			}
			totalTok++
			if tok[0] == tok[1] && tok[1] == tok[2] && tok[2] == tok[3] {
				singleChar++
			}
		}
		s.observe(data, log, nil)
	}
	rate := float64(singleChar) / float64(totalTok)
	if rate < 0.04 {
		t.Fatalf("composite token singleChar rate = %.4f (%d/%d), want >= 0.04", rate, singleChar, totalTok)
	}
}

// TestWideIntBiasKeepsSwarmSelection checks that the wide-integer bias
// leaves op-selector draws alone: with more than 256 units of op weight
// the selector is a wide IntN, and rewriting it would replace the op the
// swarm chose with one outside the case's subset.
func TestWideIntBiasKeepsSwarmSelection(t *testing.T) {
	var outside, swarmed int
	ops := make([]Op[*struct{}], 300)
	for i := range ops {
		ops[i] = Op[*struct{}]{Name: fmt.Sprintf("op%d", i), Apply: func(ft *T, _ *struct{}) {
			if sw := ft.log.swarm; sw != nil {
				swarmed++
				if !sw.allowed[i] {
					outside++
				}
			}
		}}
	}
	m := Machine[*struct{}]{
		MaxOps: 8,
		Init:   func(*T) *struct{} { return &struct{}{} },
		Ops:    ops,
	}
	s := newSearch(1, 400)
	s.maxOps = m.MaxOps
	for range 400 {
		data := s.next()
		log := &choiceLog{swarm: swarmFor(s, m.Ops), bias: biasFor(s)}
		m.exec1(data, nil, log)
		s.observe(data, log, nil)
	}
	if swarmed == 0 {
		t.Fatal("no op ran under a swarm subset")
	}
	if outside > 0 {
		t.Errorf("%d of %d ops run under a swarm subset were outside it", outside, swarmed)
	}
}
