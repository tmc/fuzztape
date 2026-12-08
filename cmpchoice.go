package fuzztape

import (
	"bytes"
	"encoding/binary"
	"hash/fnv"
	"math/bits"
	"slices"
)

// Comparison-to-choice mutation, after REDQUEEN: when an instrumented
// comparison sees an operand that equals a value some choice decoded
// to, rewrite that choice to the other operand, re-encoded in place, so
// the next run passes the comparison. Decoding is untouched: every
// mutant is an ordinary tape.

const (
	// maxCmpMutants caps the mutants made from one execution, so a
	// comparison-heavy input cannot flood the queue.
	maxCmpMutants = 64

	// maxBytesHits caps how many matching offsets inside one bytes
	// choice are rewritten for one comparison operand.
	maxBytesHits = 8
)

// cmpMutants returns tapes derived from data by copying comparison
// operands observed in tr into the choices recorded in log: exact
// replacements first, then +/-1 boundary adjustments.
func cmpMutants(data []byte, log *choiceLog, tr cmpTrace) [][]byte {
	if log == nil || len(log.choices) == 0 {
		return nil
	}
	selector := opSelectors(log)

	// Precompute raw bytes for each bytesChoice once.
	rawBytes := make([][]byte, len(log.choices))
	for i, c := range log.choices {
		if c.kind == bytesChoice && c.off <= len(data) && c.off+c.n <= len(data) {
			rawBytes[i] = New(data[c.off : c.off+c.n]).Bytes(int(c.bound))
		}
	}

	seenOut := make(map[uint64]struct{})
	var exact, near [][]byte
	addOut := func(dst *[][]byte, cand []byte) bool {
		if len(cand) > maxMutant {
			cand = cand[:maxMutant]
		}
		if bytes.Equal(cand, data) {
			return false
		}
		h := hashBytes(cand)
		if _, dup := seenOut[h]; dup {
			return false
		}
		seenOut[h] = struct{}{}
		*dst = append(*dst, cand)
		return len(exact)+len(near) >= maxCmpMutants
	}

	// Deduplicate integer comparisons within this trace.
	type intKey struct {
		a, b    uint64
		size    uint8
		isConst bool
	}
	seenInt := make(map[intKey]struct{}, len(tr.ints))
	full := false
	for _, ic := range tr.ints {
		if full {
			break
		}
		if ic.a == ic.b {
			continue
		}
		k := intKey{ic.a, ic.b, ic.size, ic.isConst}
		if _, ok := seenInt[k]; ok {
			continue
		}
		seenInt[k] = struct{}{}

		// For ConstCmp, Go's compiler places the constant in A and the
		// variable in B. For non-const Cmp, try both directions.
		pairs := [2][2]uint64{{ic.b, ic.a}, {ic.a, ic.b}}
		nPairs := 2
		if ic.isConst {
			nPairs = 1
		}
		for p := range nPairs {
			obs, target := pairs[p][0], pairs[p][1]
			if matchIntCmp(data, log, selector, rawBytes, obs, target, ic.size, &exact, &near, addOut) {
				full = true
				break
			}
		}
	}

	// Deduplicate string comparisons within this trace.
	type strKey struct{ a, b string }
	seenStr := make(map[strKey]struct{}, len(tr.strs))
	for _, sc := range tr.strs {
		if full {
			break
		}
		if sc.a == sc.b {
			continue
		}
		k := strKey{sc.a, sc.b}
		if _, ok := seenStr[k]; ok {
			continue
		}
		seenStr[k] = struct{}{}

		pairs := [2][2]string{{sc.a, sc.b}, {sc.b, sc.a}}
		for _, pair := range pairs {
			obs, target := pair[0], pair[1]
			if matchStrCmp(data, log, selector, rawBytes, obs, target, &exact, &near, addOut) {
				full = true
				break
			}
		}
	}

	if len(exact) >= maxCmpMutants {
		return exact[:maxCmpMutants]
	}
	rem := maxCmpMutants - len(exact)
	if len(near) > rem {
		near = near[:rem]
	}
	return append(exact, near...)
}

func sizeMask(size uint8) uint64 {
	switch size {
	case 1:
		return 0xff
	case 2:
		return 0xffff
	case 4:
		return 0xffffffff
	default:
		return ^uint64(0)
	}
}

func reverseBytesN(v uint64, size uint8) uint64 {
	switch size {
	case 2:
		return uint64(bits.ReverseBytes16(uint16(v)))
	case 4:
		return uint64(bits.ReverseBytes32(uint32(v)))
	case 8:
		return bits.ReverseBytes64(v)
	default:
		return v
	}
}

func matchIntCmp(
	data []byte,
	log *choiceLog,
	selector map[int]bool,
	rawBytes [][]byte,
	obs, target uint64,
	size uint8,
	exact, near *[][]byte,
	addOut func(*[][]byte, []byte) bool,
) bool {
	mask := sizeMask(size)
	obsM := obs & mask
	targetM := target & mask

	for i, c := range log.choices {
		if selector[i] || c.off > len(data) || c.off+c.n > len(data) {
			continue
		}
		switch c.kind {
		case uint64Choice:
			if (c.value & mask) == obsM {
				nv := (c.value &^ mask) | targetM
				if cand, ok := replaceChoice(data, c, nv); ok && addOut(exact, cand) {
					return true
				}
			}
			if size >= 2 && reverseBytesN(c.value&mask, size) == obsM {
				nv := (c.value &^ mask) | reverseBytesN(targetM, size)
				if cand, ok := replaceChoice(data, c, nv); ok && addOut(exact, cand) {
					return true
				}
			}

		case intNChoice:
			if c.value == obs {
				if target < c.bound {
					if cand, ok := replaceChoice(data, c, target); ok && addOut(exact, cand) {
						return true
					}
				}
				if target+1 < c.bound {
					if cand, ok := replaceChoice(data, c, target+1); ok && addOut(near, cand) {
						return true
					}
				}
				if target > 0 && target-1 < c.bound {
					if cand, ok := replaceChoice(data, c, target-1); ok && addOut(near, cand) {
						return true
					}
				}
			}

		case byteChoice:
			if size == 1 {
				if c.value == obsM && targetM <= 0xff {
					if cand, ok := replaceChoice(data, c, targetM); ok && addOut(exact, cand) {
						return true
					}
				}
				// Printable ASCII mapping used by StringASCII: ' ' + b%95.
				if obsM >= ' ' && obsM <= '~' && targetM >= ' ' && targetM <= '~' &&
					uint64(' ')+c.value%95 == obsM {
					if cand, ok := replaceChoice(data, c, targetM-' '); ok && addOut(exact, cand) {
						return true
					}
				}
			}
			// Consecutive byteChoice run matching a 2/4/8-byte integer
			// (e.g. fuzztape.Uint32 / Int64 fixed() default branch).
			if size >= 2 && i+int(size) <= len(log.choices) {
				if cand, ok := matchByteRun(data, log.choices[i:i+int(size)], obsM, targetM, size); ok {
					if addOut(exact, cand) {
						return true
					}
				}
			}

		case bytesChoice:
			raw := rawBytes[i]
			// 1. Length comparison.
			if c.value == obs {
				if target <= c.bound {
					if cand, ok := replaceBytesLen(data, c, raw, int(target)); ok && addOut(exact, cand) {
						return true
					}
				}
				if target+1 <= c.bound {
					if cand, ok := replaceBytesLen(data, c, raw, int(target+1)); ok && addOut(near, cand) {
						return true
					}
				}
				if target > 0 && target-1 <= c.bound {
					if cand, ok := replaceBytesLen(data, c, raw, int(target-1)); ok && addOut(near, cand) {
						return true
					}
				}
			}
			// 2. Content comparison (byte or multi-byte LE/BE window).
			if len(raw) >= int(size) {
				if matchBytesContent(data, c, raw, obsM, targetM, size, exact, addOut) {
					return true
				}
			}
		}
	}
	return false
}

func matchByteRun(data []byte, run []choice, obsM, targetM uint64, size uint8) ([]byte, bool) {
	firstOff := run[0].off
	for j, rc := range run {
		if rc.kind != byteChoice || rc.over || rc.n != 1 || rc.off != firstOff+j {
			return nil, false
		}
	}
	if firstOff+int(size) > len(data) {
		return nil, false
	}
	var le, be uint64
	for j := range int(size) {
		b := uint64(data[firstOff+j])
		le |= b << (8 * j)
		be = (be << 8) | b
	}
	if le == obsM {
		out := slices.Clone(data)
		for j := range int(size) {
			out[firstOff+j] = byte(targetM >> (8 * j))
		}
		return out, true
	}
	if be == obsM {
		out := slices.Clone(data)
		for j := range int(size) {
			out[firstOff+j] = byte(targetM >> (8 * (int(size) - 1 - j)))
		}
		return out, true
	}
	return nil, false
}

func matchBytesContent(
	data []byte,
	c choice,
	raw []byte,
	obsM, targetM uint64,
	size uint8,
	exact *[][]byte,
	addOut func(*[][]byte, []byte) bool,
) bool {
	var obsLE, targetLE, obsBE, targetBE [8]byte
	switch size {
	case 1:
		obsLE[0], targetLE[0] = byte(obsM), byte(targetM)
	case 2:
		binary.LittleEndian.PutUint16(obsLE[:2], uint16(obsM))
		binary.LittleEndian.PutUint16(targetLE[:2], uint16(targetM))
		binary.BigEndian.PutUint16(obsBE[:2], uint16(obsM))
		binary.BigEndian.PutUint16(targetBE[:2], uint16(targetM))
	case 4:
		binary.LittleEndian.PutUint32(obsLE[:4], uint32(obsM))
		binary.LittleEndian.PutUint32(targetLE[:4], uint32(targetM))
		binary.BigEndian.PutUint32(obsBE[:4], uint32(obsM))
		binary.BigEndian.PutUint32(targetBE[:4], uint32(targetM))
	case 8:
		binary.LittleEndian.PutUint64(obsLE[:8], obsM)
		binary.LittleEndian.PutUint64(targetLE[:8], targetM)
		binary.BigEndian.PutUint64(obsBE[:8], obsM)
		binary.BigEndian.PutUint64(targetBE[:8], targetM)
	}
	n := int(size)
	hits := 0
	for pos := 0; pos+n <= len(raw) && hits < maxBytesHits; pos++ {
		if bytes.Equal(raw[pos:pos+n], obsLE[:n]) {
			buf := slices.Clone(raw)
			copy(buf[pos:pos+n], targetLE[:n])
			if cand, ok := replaceBytesContent(data, c, buf); ok {
				hits++
				if addOut(exact, cand) {
					return true
				}
			}
		}
		if n >= 2 && !bytes.Equal(obsLE[:n], obsBE[:n]) && bytes.Equal(raw[pos:pos+n], obsBE[:n]) {
			buf := slices.Clone(raw)
			copy(buf[pos:pos+n], targetBE[:n])
			if cand, ok := replaceBytesContent(data, c, buf); ok {
				hits++
				if addOut(exact, cand) {
					return true
				}
			}
		}
	}
	return false
}

func matchStrCmp(
	data []byte,
	log *choiceLog,
	selector map[int]bool,
	rawBytes [][]byte,
	obs, target string,
	exact, near *[][]byte,
	addOut func(*[][]byte, []byte) bool,
) bool {
	for i, c := range log.choices {
		if selector[i] || c.off > len(data) || c.off+c.n > len(data) {
			continue
		}
		switch c.kind {
		case bytesChoice:
			raw := rawBytes[i]
			if string(raw) == obs {
				if uint64(len(target)) <= c.bound {
					if cand, ok := replaceBytesContent(data, c, []byte(target)); ok && addOut(exact, cand) {
						return true
					}
				}
				continue
			}
			if len(obs) > 0 {
				if idx := bytes.Index(raw, []byte(obs)); idx >= 0 {
					newLen := len(raw) - len(obs) + len(target)
					if newLen >= 0 && uint64(newLen) <= c.bound {
						buf := slices.Concat(raw[:idx], []byte(target), raw[idx+len(obs):])
						if cand, ok := replaceBytesContent(data, c, buf); ok && addOut(exact, cand) {
							return true
						}
					}
				}
			}

		case intNChoice:
			// Recognize StringASCII(max): intNChoice(value=L) followed by L byteChoices.
			L := int(c.value)
			if L == len(obs) && i+1+L <= len(log.choices) && uint64(len(target)) < c.bound && isPrintableASCII(target) {
				ok := true
				endOff := c.off + c.n
				for j := range L {
					bc := log.choices[i+1+j]
					if bc.kind != byteChoice || bc.off > len(data) || bc.off+bc.n > len(data) {
						ok = false
						break
					}
					if byte(' '+bc.value%95) != obs[j] {
						ok = false
						break
					}
					endOff = bc.off + bc.n
				}
				if ok {
					lenEnc, okLen := encodeChoice(c, uint64(len(target)))
					if okLen {
						enc := make([]byte, len(lenEnc)+len(target))
						copy(enc, lenEnc)
						for j := range len(target) {
							enc[len(lenEnc)+j] = target[j] - ' '
						}
						cand := slices.Concat(data[:c.off], enc, data[endOff:])
						if addOut(exact, cand) {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func isPrintableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

func replaceChoice(data []byte, c choice, v uint64) ([]byte, bool) {
	enc, ok := encodeChoice(c, v)
	if !ok {
		return nil, false
	}
	return slices.Concat(data[:c.off], enc, data[c.off+c.n:]), true
}

func replaceBytesLen(data []byte, c choice, raw []byte, newLen int) ([]byte, bool) {
	if newLen < 0 || uint64(newLen) > c.bound {
		return nil, false
	}
	buf := make([]byte, newLen)
	copy(buf, raw)
	return replaceBytesContent(data, c, buf)
}

func replaceBytesContent(data []byte, c choice, content []byte) ([]byte, bool) {
	enc, ok := encodeChoice(c, uint64(len(content)))
	if !ok {
		return nil, false
	}
	copy(enc[len(enc)-len(content):], content)
	return slices.Concat(data[:c.off], enc, data[c.off+c.n:]), true
}

func hashBytes(b []byte) uint64 {
	h := fnv.New64a()
	h.Write(b)
	return h.Sum64()
}
