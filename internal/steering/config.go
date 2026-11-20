// Package steering passes an optional search policy to one copy of a machine.
package steering

// Config is embedded under a private name in Machine. Its only method is
// private to this package, so embedding it adds no public Machine methods.
type Config struct {
	propose func([]byte, []Draw, bool) [][]byte
}

func (c *Config) config() *Config { return c }

// Set installs f on the machine copy that steer.Run is about to run.
func Set(m interface{ config() *Config }, f func([]byte, []Draw, bool) [][]byte) {
	m.config().propose = f
}

// Get returns the proposal function, or nil for an ordinary run.
func Get(c Config) func([]byte, []Draw, bool) [][]byte { return c.propose }

// A Draw describes one read from a tape.
type Draw struct {
	// Kind is the read: "byte", "bool", "intN", "uint64", "bytes" or
	// "advance". An input patch cannot change an "advance" read: its
	// bytes are decoded by a consumer outside the tape.
	Kind string

	// Bound is the argument of the read: n for "intN", max for
	// "bytes", and 0 otherwise.
	Bound uint64

	// Value is what the read decoded to; for "bytes", the length.
	Value uint64

	// Off and Len locate the read's bytes in the input. A read that ran
	// past the end of the input was served zeros it does not hold, and
	// has a Len short of its encoding.
	Off, Len int

	// Label is the label of the innermost span the read is in: the name
	// of the op that drew it, or of a generator such as "StringASCII" or
	// "char". The reads that select ops are in no span and have Label "".
	Label string
}
