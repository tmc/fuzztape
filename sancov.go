//go:build gc && !libfuzzer && go1.26 && !go1.28

package fuzztape

import "unsafe"

// The linker defines these two symbols around the 8-bit edge counters
// the compiler emits under -d=libfuzzer (cmd/link/internal/ld/data.go),
// and leaves them adjacent and empty when no package was compiled that
// way. Nothing in the standard library defines them outside the
// libfuzzer build tag, so these zero-size declarations are the only
// definitions and link without error.
//
// The constraint above is a ceiling, kept by the build rather than by
// the user: a future Go could define or block these symbols, and then
// every program importing fuzztape would fail to link, guided or not.
// On a Go release past the ceiling sancov_other.go compiles instead and
// Machine.Run runs unguided, saying why. Raise the ceiling only after
// checking the release; TestSancovCeiling fails on a toolchain past it.

//go:linkname sancovStart runtime.__start___sancov_cntrs
var sancovStart [0]byte

//go:linkname sancovStop runtime.__stop___sancov_cntrs
var sancovStop [0]byte

// sancovLinked reports whether this build reads the edge counters.
const sancovLinked = true

// sancovCounters returns the process's edge counters, one byte per
// instrumented edge, or nil if no package was compiled with -d=libfuzzer.
func sancovCounters() []byte {
	start := uintptr(unsafe.Pointer(&sancovStart))
	stop := uintptr(unsafe.Pointer(&sancovStop))
	if stop <= start {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(&sancovStart)), stop-start)
}
