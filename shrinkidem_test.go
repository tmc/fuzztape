package fuzztape

import (
	"bytes"
	"testing"
)

// TestShrinkIdempotent checks that shrinking is a fixed point: shrinking
// a shrunk input again returns it unchanged, under both shrinkers. The
// selffuzz spike found -fuzztape.shrink=bytes stopping after one round on
// 43 of 46 generated machines, so that a second shrink went further.
func TestShrinkIdempotent(t *testing.T) {
	for _, mode := range []string{"bytes", "choices"} {
		t.Run(mode, func(t *testing.T) {
			setShrink(t, mode)
			for _, c := range benchCases() {
				for _, in := range failingInputs(t, c, 3) {
					once := c.shrink(t, in)
					twice := c.shrink(t, once)
					if !bytes.Equal(once, twice) {
						t.Errorf("%s: shrunk %x to %x (%s), and that to %x (%s)", c.name, in,
							once, render(c.exec(once)), twice, render(c.exec(twice)))
					}
				}
			}
		})
	}
}
