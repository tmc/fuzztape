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

// Magic reports whether v is the one value of 2⁶⁴ that opens the
// lock's back door: random inputs never find it, and a comparison
// operand gives it away.
func Magic(v uint64) bool {
	return v == 0x5eedf00dcafe1234
}
