package fuzztape

import (
	"bytes"
	"math/rand"
	"slices"
)

// opMutKind is a bitmask of op-level mutation operators.
type opMutKind uint8

const (
	opMutDelete opMutKind = 1 << iota
	opMutDuplicate
	opMutSwap
	opMutMove
	opMutSplice

	opMutAll = opMutDelete | opMutDuplicate | opMutSwap | opMutMove | opMutSplice
)

const opPoolCap = 64

// opMutDefaultMask is the default op-level mutation operator mask used by new
// searches. Tests may override it temporarily for ablation testing.
var opMutDefaultMask = opMutAll

func defaultOpMutMask() opMutKind {
	return opMutDefaultMask
}

// opRegions returns the byte regions of the complete top-level op spans
// recorded in log, in execution order. Init is excluded, and collection
// stops at the first op that ran past the end of data.
func opRegions(log *choiceLog, dataLen int) []region {
	if log == nil {
		return nil
	}
	var ops []region
	for k, s := range log.spans {
		if (k == 0 && s.label == "Init") || s.depth != 0 {
			continue
		}
		if s.start >= s.end || s.end > len(log.choices) {
			continue
		}
		first, last := log.choices[s.start], log.choices[s.end-1]
		if last.over || first.off < 0 || last.off+last.n > dataLen {
			break
		}
		ops = append(ops, region{start: first.off, end: last.off + last.n})
	}
	return ops
}

// recordOps samples up to two complete op spans from data into s.opPool
// for the op-level splice operator, without consuming s.mut.
func (s *search) recordOps(data []byte, log *choiceLog) {
	ops := opRegions(log, len(data))
	if len(ops) == 0 {
		return
	}
	add := func(r region) {
		if r.start >= r.end {
			return
		}
		cp := slices.Clone(data[r.start:r.end])
		if len(s.opPool) < opPoolCap {
			s.opPool = append(s.opPool, cp)
		} else {
			s.opPool[s.opPoolPos%opPoolCap] = cp
		}
		s.opPoolPos++
	}
	add(ops[s.opPoolPos%len(ops)])
	if len(ops) >= 2 {
		add(ops[(s.opPoolPos+len(ops)/2)%len(ops)])
	}
}

// mutateOps returns a mutant of data produced by applying one op-level edit
// (delete, duplicate, swap, move, or splice) enabled in mask, keeping each
// op's selector and argument choices intact. It returns false if no enabled
// operator applies or if every attempt was a no-op.
func mutateOps(rng *rand.Rand, data []byte, log *choiceLog, pool [][]byte, mask opMutKind) ([]byte, bool) {
	return mutateOpsNear(rng, data, log, pool, mask, -1)
}

// mutateOpsNear is mutateOps that, when focusOp >= 0, prefers op-level edits
// near the op index where T.Target last improved.
func mutateOpsNear(rng *rand.Rand, data []byte, log *choiceLog, pool [][]byte, mask opMutKind, focusOp int) ([]byte, bool) {
	if mask == 0 || log == nil {
		return nil, false
	}
	ops := opRegions(log, len(data))
	if len(ops) == 0 {
		return nil, false
	}
	if focusOp >= len(ops) {
		focusOp = len(ops) - 1
	}
	var avail [5]opMutKind
	nAvail := 0
	if mask&opMutDelete != 0 && len(ops) >= 2 {
		avail[nAvail] = opMutDelete
		nAvail++
	}
	if mask&opMutDuplicate != 0 && len(ops) >= 1 {
		avail[nAvail] = opMutDuplicate
		nAvail++
	}
	if mask&opMutSwap != 0 && len(ops) >= 2 {
		avail[nAvail] = opMutSwap
		nAvail++
	}
	if mask&opMutMove != 0 && len(ops) >= 2 {
		avail[nAvail] = opMutMove
		nAvail++
	}
	if mask&opMutSplice != 0 && len(ops) >= 1 && len(pool) > 0 {
		avail[nAvail] = opMutSplice
		nAvail++
	}
	if nAvail == 0 {
		return nil, false
	}
	used := min(max(ops[len(ops)-1].end, log.consumed()), len(data))

	for range 4 {
		kind := avail[rng.Intn(nAvail)]
		useFocus := focusOp >= 0 && rng.Intn(4) != 0
		focus := -1
		if useFocus {
			focus = focusOp
		}
		out, ok := applyOpMut(rng, data, ops, used, pool, kind, focus)
		if !ok {
			continue
		}
		if len(out) > maxMutant {
			out = out[:maxMutant]
		}
		if bytes.Equal(out, data[:used]) {
			continue
		}
		return out, true
	}
	return nil, false
}

// pickNear returns a random index in [max(0, center-lo), min(n-1, center+hi)].
func pickNear(rng *rand.Rand, n, center, lo, hi int) int {
	a := max(0, center-lo)
	b := min(n-1, center+hi)
	if a >= b {
		return a
	}
	return a + rng.Intn(b-a+1)
}

func applyOpMut(rng *rand.Rand, data []byte, ops []region, used int, pool [][]byte, kind opMutKind, focus int) ([]byte, bool) {
	n := len(ops)
	switch kind {
	case opMutDelete:
		var i int
		if focus >= 0 {
			// Prefer deleting an op near focus (especially just after it),
			// avoiding deleting focus itself when another nearby op exists.
			i = pickNear(rng, n, focus, 2, 3)
			if i == focus {
				if focus+1 < n {
					i = focus + 1
				} else if focus > 0 {
					i = focus - 1
				}
			}
		} else {
			i = rng.Intn(n)
		}
		return slices.Concat(data[:ops[i].start], data[ops[i].end:used]), true

	case opMutDuplicate:
		var i int
		if focus >= 0 {
			// Prefer duplicating the op that just improved the target (or
			// one immediately preceding it).
			if rng.Intn(2) == 0 {
				i = focus
			} else {
				i = pickNear(rng, n, focus, 2, 0)
			}
		} else {
			i = rng.Intn(n)
		}
		op := data[ops[i].start:ops[i].end]
		return slices.Concat(data[:ops[i].end], op, data[ops[i].end:used]), true

	case opMutSwap:
		var i, j int
		if focus >= 0 {
			i = pickNear(rng, n, focus, 2, 2)
			j = pickNear(rng, n, focus, 3, 3)
			if j == i {
				j = rng.Intn(n - 1)
				if j >= i {
					j++
				}
			}
		} else {
			i = rng.Intn(n)
			j = rng.Intn(n - 1)
			if j >= i {
				j++
			}
		}
		if i > j {
			i, j = j, i
		}
		opi := data[ops[i].start:ops[i].end]
		opj := data[ops[j].start:ops[j].end]
		if bytes.Equal(opi, opj) {
			return nil, false
		}
		return slices.Concat(data[:ops[i].start], opj, data[ops[i].end:ops[j].start], opi, data[ops[j].end:used]), true

	case opMutMove:
		var src, dst int
		if focus >= 0 {
			src = pickNear(rng, n, focus, 2, 3)
			dst = pickNear(rng, n, focus, 3, 3)
			if dst == src {
				dst = rng.Intn(n - 1)
				if dst >= src {
					dst++
				}
			}
		} else {
			src = rng.Intn(n)
			dst = rng.Intn(n - 1)
			if dst >= src {
				dst++
			}
		}
		op := data[ops[src].start:ops[src].end]
		if src < dst {
			return slices.Concat(data[:ops[src].start], data[ops[src].end:ops[dst].end], op, data[ops[dst].end:used]), true
		}
		return slices.Concat(data[:ops[dst].start], op, data[ops[dst].start:ops[src].start], data[ops[src].end:used]), true

	case opMutSplice:
		donor := pool[rng.Intn(len(pool))]
		if rng.Intn(2) == 0 {
			// Insert donor before an op or at the end of the op sequence.
			var pos int
			if focus >= 0 {
				pos = pickNear(rng, n+1, focus+1, 1, 2)
			} else {
				pos = rng.Intn(n + 1)
			}
			var at int
			if pos == n {
				at = ops[n-1].end
			} else {
				at = ops[pos].start
			}
			return slices.Concat(data[:at], donor, data[at:used]), true
		}
		// Replace one op with donor.
		var i int
		if focus >= 0 {
			i = pickNear(rng, n, focus, 1, 2)
		} else {
			i = rng.Intn(n)
		}
		if bytes.Equal(data[ops[i].start:ops[i].end], donor) {
			return nil, false
		}
		return slices.Concat(data[:ops[i].start], donor, data[ops[i].end:used]), true
	}
	return nil, false
}
