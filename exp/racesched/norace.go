//go:build !race

package racesched

import (
	"testing"
	"unsafe"

	"github.com/tmc/fuzztape"
)

func raceOff()                   {}
func raceOn()                    {}
func raceAcquire(unsafe.Pointer) {}
func raceRelease(unsafe.Pointer) {}

func raceReleaseMerge(unsafe.Pointer) {}

// Main runs the tests in m and returns the exit code. Call it from
// TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(racesched.Main(m)) }
//
// Under -race it first starts the test binary again with the race
// detector configured for [Scheduler]. Without -race it just runs m.
func Main(m *testing.M) int { return m.Run() }

type detector struct{}

func (*detector) start(*fuzztape.T) {}

func (*Scheduler) check(func(string, ...any)) {}
