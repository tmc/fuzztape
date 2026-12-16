//go:build !race

package racesched_test

import "testing"

// TestNoRaceIsNoOp shows that without -race the scheduler still
// schedules but detects nothing: the racy machine passes.
func TestNoRaceIsNoOp(t *testing.T) {
	t.Chdir(t.TempDir())
	lazyMachine().Run(t, 300)
	safeMachine().Run(t, 300)
}
