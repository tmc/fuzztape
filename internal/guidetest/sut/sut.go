// Package sut is a system under test for fuzztape's coverage-guidance
// tests: a lock that opens after a sequence of keys.
package sut

// A Lock opens after its four keys are turned in order.
type Lock struct {
	stage int
}

// Turn turns key and reports the stage the lock has reached. A wrong
// key resets it.
func (l *Lock) Turn(key int) int {
	if key == (l.stage*7+3)%16 {
		l.stage++
	} else {
		l.stage = 0
	}
	return l.stage
}
