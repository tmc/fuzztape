package fuzztape

import "math/rand"

// wideIntBiasEnabled controls Round 5 Mechanism 3: generation-time small-value
// and boundary clustering for wide IntN(n > 256) draws in Machine.Run.
// Overridden in tests for ablation.
var wideIntBiasEnabled = true

// lowEntropyBiasEnabled controls Round 5 Mechanism 4: generation-time
// low-entropy / sub-alphabet bias for StringASCII "char" draws and small-domain
// non-selector IntN(8..256) draws in Machine.Run. Overridden in tests for ablation.
var lowEntropyBiasEnabled = true

// genBias holds per-case generation-time choice bias state used ONLY during
// fresh random case generation in Machine.Run. It rewrites bytes in-place on
// the input tape using the existing Tape encodings (e.g. encodeIntN) so the
// resulting tape is an ordinary self-contained []byte that Machine.Exec
// replays and shrinks identically with zero wire-format change.
type genBias struct {
	rng        *rand.Rand
	wide       bool
	lowEntropy bool
	charAlpha  []byte
	palettes   map[int][]int
}

// biasFor returns a per-case generation-time bias state for the random input
// s.next just returned, or nil for non-random inputs or when no bias is active
// on this case.
func biasFor(s *search) *genBias {
	if !s.random {
		return nil
	}
	wide := wideIntBiasEnabled && s.bias.Intn(2) == 0
	lowEnt := lowEntropyBiasEnabled && s.bias.Intn(5) == 0
	if !wide && !lowEnt {
		return nil
	}
	return &genBias{
		rng:        s.bias,
		wide:       wide,
		lowEntropy: lowEnt,
	}
}

// rewriteIntN applies generation-time bias to an IntN(n) draw in-place on
// t.data using encodeIntN. Op-selector draws, the only draws outside every
// span (len(t.log.open) == 0), are left alone: the swarm may have written
// its selection there.
func (b *genBias) rewriteIntN(t *Tape, n int) {
	if t.over || t.pos >= len(t.data) || t.log == nil || len(t.log.open) == 0 {
		return
	}
	if n > 256 {
		b.rewriteWideInt(t, n)
		return
	}
	if b.lowEntropy && n >= 8 && n <= 256 {
		b.rewriteSmallPalette(t, n)
	}
}

// rewriteWideInt biases a wide IntN(n) draw (n > 256) in-place on t.data
// toward small magnitudes and boundaries using encodeIntN. It leaves t.data
// untouched if the tape is overrun or lacks room for the encoding.
func (b *genBias) rewriteWideInt(t *Tape, n int) {
	if !b.wide || n <= 256 || t.over || t.pos >= len(t.data) {
		return
	}
	if b.rng.Intn(2) != 0 {
		return
	}
	var v int
	switch b.rng.Intn(10) {
	case 0, 1, 2:
		v = b.rng.Intn(min(n, 256))
	case 3, 4, 5:
		v = b.rng.Intn(min(n, 2048))
	case 6, 7:
		v = b.rng.Intn(min(n, 16))
	default:
		p2 := min(prevPow2(n), n-1)
		bounds := [...]int{0, 1, 2, n - 1, n - 2, p2, max(0, p2-1)}
		v = bounds[b.rng.Intn(len(bounds))]
	}
	if enc, ok := encodeIntN(nil, uint64(n), uint64(v)); ok && t.pos+len(enc) <= len(t.data) {
		copy(t.data[t.pos:], enc)
	}
}

// rewriteSmallPalette biases non-selector IntN(n) draws (8 <= n <= 256) toward
// a per-case small palette of 1..3 values, mirroring sub-alphabet sampling for
// character/token/key draws without altering Tape.IntN decoding.
func (b *genBias) rewriteSmallPalette(t *Tape, n int) {
	if b.rng.Intn(10) == 0 {
		return
	}
	if b.palettes == nil {
		b.palettes = make(map[int][]int, 2)
	}
	pal := b.palettes[n]
	if pal == nil {
		sz := 1
		if b.rng.Intn(2) == 0 {
			sz = 2 + b.rng.Intn(2) // 2 or 3
		}
		pal = make([]int, sz)
		for i := range pal {
			pal[i] = b.rng.Intn(n)
		}
		b.palettes[n] = pal
	}
	v := pal[b.rng.Intn(len(pal))]
	if enc, ok := encodeIntN(nil, uint64(n), uint64(v)); ok && t.pos+len(enc) <= len(t.data) {
		copy(t.data[t.pos:], enc)
	}
}

// rewriteCharByte biases a Tape.Byte() draw inside a StringASCII "char" span
// toward a per-case sub-alphabet of 1..4 printable ASCII characters.
func (b *genBias) rewriteCharByte(t *Tape) {
	if !b.lowEntropy || t.over || t.pos >= len(t.data) || t.log == nil || len(t.log.open) == 0 {
		return
	}
	if t.log.spans[t.log.open[len(t.log.open)-1]].label != "char" {
		return
	}
	if b.charAlpha == nil {
		sz := 1
		if b.rng.Intn(2) == 0 {
			sz = 2 + b.rng.Intn(3) // 2..4
		}
		b.charAlpha = make([]byte, sz)
		for i := range b.charAlpha {
			b.charAlpha[i] = byte(b.rng.Intn(95))
		}
	}
	t.data[t.pos] = b.charAlpha[b.rng.Intn(len(b.charAlpha))]
}
