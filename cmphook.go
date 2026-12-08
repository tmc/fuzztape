//go:build gc && !libfuzzer && go1.26 && !go1.28

package fuzztape

import _ "unsafe" // for go:linkname

// These declare the symbols the comparison overlay's trace.go defines
// with a push //go:linkname. Without the overlay nothing in the standard
// library defines them, so these are their only definitions and every
// build links. They carry the same version ceiling as sancov.go, for the
// same reason: a release that defined or blocked them would break every
// importer's link. Past it this file is left out, nothing sets the
// hooks, and calibration records no comparisons.

//go:linkname cmpIntHook internal/fuzz.fuzztapeIntHook
var cmpIntHook func(a, b uint64, size uint8, isConst bool, pc uint)

//go:linkname cmpStrHook internal/fuzz.fuzztapeStrHook
var cmpStrHook func(a, b string, pc uint)

func init() {
	cmpIntHook = recordIntCmp
	cmpStrHook = recordStrCmp
}
