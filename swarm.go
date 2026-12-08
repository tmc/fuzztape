package fuzztape

import "math/rand"

// swarmDefaultEnabled controls whether generation-time swarm testing is
// enabled in Machine.Run. Overridden in tests for ablation.
var swarmDefaultEnabled = true

// swarmState holds the per-case op subsetting state used during fresh
// random case generation in Machine.Run. It rewrites op-selector bytes
// in-place on the input tape before Tape.IntN reads them, so the resulting
// tape is an ordinary self-contained []byte that Machine.Exec replays and
// shrinks identically without any wire-format change.
type swarmState struct {
	rng     *rand.Rand
	weights []int
	totalW  int
	allowed []bool
}

// newSwarmState initializes a per-case swarm state respecting op weights.
func newSwarmState[S any](rng *rand.Rand, ops []Op[S]) *swarmState {
	weights := make([]int, len(ops))
	totalW := 0
	for i := range ops {
		w := max(ops[i].Weight, 1)
		weights[i] = w
		totalW += w
	}
	st := &swarmState{
		rng:     rng,
		weights: weights,
		totalW:  totalW,
		allowed: make([]bool, len(ops)),
	}
	st.rerandomize()
	return st
}

// rerandomize draws a fresh non-empty subset of ops. It draws a disabling
// probability p_disabled uniformly on [64, 240)/255 (~[0.25, 0.94]), picks
// one guaranteed-enabled op weighted by Op.Weight, and disables each other
// op independently with probability p_disabled.
func (sw *swarmState) rerandomize() {
	pDisabled := 64 + sw.rng.Intn(176)
	keep := 0
	if sw.totalW > 0 {
		pick := sw.rng.Intn(sw.totalW)
		for i, w := range sw.weights {
			if pick < w {
				keep = i
				break
			}
			pick -= w
		}
	}
	for i := range sw.allowed {
		sw.allowed[i] = i == keep || sw.rng.Intn(255) >= pDisabled
	}
}

// swarmSelect picks an op from the swarm-allowed subset of enabled, weighted
// by op Weight, and returns the Tape.IntN(total) encoding that selects it.
// It returns false when all enabled ops are allowed or when none of the
// currently When-enabled ops are in the swarm subset (falling back to the
// tape's existing random bytes so When-guarded machines never get stuck).
func swarmSelect[S any](sw *swarmState, ops []Op[S], enabled []int, total int) ([]byte, bool) {
	subTotal := 0
	for _, i := range enabled {
		if i < len(sw.allowed) && sw.allowed[i] {
			subTotal += max(ops[i].Weight, 1)
		}
	}
	if subTotal == 0 || subTotal == total {
		return nil, false
	}
	pick := sw.rng.Intn(subTotal)
	base := 0
	for _, i := range enabled {
		w := max(ops[i].Weight, 1)
		if i < len(sw.allowed) && sw.allowed[i] {
			if pick < w {
				return encodeIntN(nil, uint64(total), uint64(base+pick))
			}
			pick -= w
		}
		base += w
	}
	return nil, false
}
