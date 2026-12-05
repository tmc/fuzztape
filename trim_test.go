package fuzztape

import (
	"math/rand"
	"testing"
)

// TestShrinkDropsUnreadTail checks that a shrunk input ends at the last
// byte its sequence read, under both shrinkers. Deleting a middle op's
// bytes can move the failure earlier without shortening the input, which
// used to leave bytes behind that no choice read. The choice shrinker
// leaves no such tail on the canary machine, so only the bytes run pins
// the trim.
func TestShrinkDropsUnreadTail(t *testing.T) {
	for _, shrinker := range []string{"choice", "bytes"} {
		t.Run(shrinker, func(t *testing.T) {
			t.Setenv(shrinkEnv, shrinker)
			checkShrinkDropsUnreadTail(t)
		})
	}
}

func checkShrinkDropsUnreadTail(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	shrunk := 0
	for shrunk < 20 {
		data := make([]byte, 16+rng.Intn(496))
		rng.Read(data)
		if canary.exec1(data, nil, nil).Failure == nil {
			continue
		}
		shrunk++
		out, _ := canary.shrink(t, data, nil, nil)
		log := new(choiceLog)
		if canary.exec1(out, nil, log).Failure == nil {
			t.Fatalf("shrunk input %x passes", out)
		}
		if end := log.consumed(); end != len(out) {
			t.Errorf("shrunk input %x: %d bytes, sequence read %d", out, len(out), end)
		}
	}
}
