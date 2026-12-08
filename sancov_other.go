//go:build !(gc && !libfuzzer && go1.26 && !go1.28)

package fuzztape

// sancovLinked reports whether this build reads the edge counters. It
// does not: the toolchain is past the ceiling in sancov.go, is not gc,
// or the build uses the libfuzzer tag, under which the runtime itself
// defines the counter bounds and rejects a reference from outside the
// standard library.
const sancovLinked = false

// sancovCounters returns nil: this build does not read edge counters.
func sancovCounters() []byte { return nil }
