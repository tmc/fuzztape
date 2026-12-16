package racesched

import "time"

// SetStepTimeout sets the step timeout to d and returns a function
// that restores it.
func SetStepTimeout(d time.Duration) (restore func()) {
	old := stepTimeout
	stepTimeout = d
	return func() { stepTimeout = old }
}
