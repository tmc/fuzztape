// Package guidance says which Go toolchains fuzztape guides Machine.Run
// on. The build constraint in the root package's sancov.go is the
// authority; TestSancovCeiling there checks that Supported agrees with it.
package guidance

import "strings"

// Versions names the Go releases Supported accepts, for messages.
const Versions = "go1.26 and go1.27"

// Supported reports whether fuzztape reads edge counters when built by
// the Go toolchain whose go env GOVERSION is goversion.
func Supported(goversion string) bool {
	v, ok := strings.CutPrefix(strings.TrimPrefix(goversion, "devel "), "go1.")
	if !ok {
		return false
	}
	n, digits := 0, 0
	for ; digits < len(v) && '0' <= v[digits] && v[digits] <= '9'; digits++ {
		n = n*10 + int(v[digits]-'0')
	}
	return digits > 0 && n >= 26 && n < 28
}
