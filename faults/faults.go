// Package faults provides tape-driven fault injection for fuzztape
// machines.
//
// A [ReadWriter] wraps the I/O endpoint a system under test reads and
// writes through; the op constructors return [fuzztape.Op] values that
// arm it with errors and drops drawn from the tape. Because faults come
// off the same tape as regular ops, a shrunk failing input answers
// which single fault, at which point in which sequence, breaks the
// invariant.
//
// A [Conn] does the same for a [net.Conn], adding the faults a network
// connection has and a byte stream does not: deadline timeouts and
// half-closes. An [FS] arms faults on an [io/fs.FS] and the files
// opened through it.
//
// A [Point] can fail a call once or keep failing it until disarmed.
// [FailOp] lets the tape choose when the fault fires.
package faults

import (
	"io"
	"math"
	"sync"
	"time"

	"github.com/tmc/fuzztape"
)

// A ReadWriter wraps an io.ReadWriter with armed, one-shot faults.
// The zero value is not usable; set RW.
type ReadWriter struct {
	// RW is the wrapped endpoint.
	RW io.ReadWriter

	mu       sync.Mutex
	readErr  error
	after    int    // bytes left to deliver before afterErr
	afterErr error  // armed by FailReadAfter; nil when disarmed
	afterGen uint64 // counts armings, so a Read in flight across one is not charged to it
	writeErr error
	drop     int
	short    bool
	shortN   int
	shortErr error
}

// Read returns the armed read error, if any, and disarms it. Otherwise
// it reads from RW, limited by an armed [ReadWriter.FailReadAfter] to the
// bytes that fault has left to deliver.
func (f *ReadWriter) Read(p []byte) (int, error) {
	f.mu.Lock()
	err := f.readErr
	f.readErr = nil
	gen := f.afterGen
	if err == nil && f.afterErr != nil {
		if f.after == 0 {
			err = f.afterErr // sticky, as a reset is
		} else {
			p = p[:min(len(p), f.after)]
		}
	}
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	n, err := f.RW.Read(p)
	f.mu.Lock()
	if f.afterErr != nil && f.afterGen == gen && n > 0 {
		f.after -= min(n, f.after)
	}
	f.mu.Unlock()
	return n, err
}

// Write applies the armed faults, at most one per call, and disarms the
// one it applies. They are checked in this order: a drop discards the
// write and reports it as complete; an armed write error returns it with
// no bytes written; an armed short write passes a prefix to RW. With
// none armed, Write writes to RW.
func (f *ReadWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	if f.drop > 0 {
		f.drop--
		f.mu.Unlock()
		return len(p), nil
	}
	if err := f.writeErr; err != nil {
		f.writeErr = nil
		f.mu.Unlock()
		return 0, err
	}
	if f.short {
		n, err := f.shortN, f.shortErr
		f.short, f.shortN, f.shortErr = false, 0, nil
		f.mu.Unlock()
		return f.shortWrite(p, n, err)
	}
	f.mu.Unlock()
	return f.RW.Write(p)
}

// shortWrite passes the first n bytes of p to RW and reports err. The
// count is the one RW reported, not n: a fault that lied about how much
// reached the medium would be testing the harness, not the system. An
// error from RW itself wins over err, because it is what a real caller
// would see. A nil err on a short count becomes [io.ErrShortWrite], as
// the io.Writer contract requires.
func (f *ReadWriter) shortWrite(p []byte, n int, err error) (int, error) {
	n = min(n, len(p))
	w, werr := f.RW.Write(p[:n])
	if werr != nil {
		return w, werr
	}
	if err == nil && w < len(p) {
		err = io.ErrShortWrite
	}
	return w, err
}

// Reset disarms every armed fault, so faults armed for one endpoint do
// not carry over when RW is replaced, for example on a reconnect.
func (f *ReadWriter) Reset() {
	f.mu.Lock()
	f.readErr, f.writeErr, f.drop = nil, nil, 0
	f.after, f.afterErr = 0, nil
	f.afterGen++
	f.short, f.shortN, f.shortErr = false, 0, nil
	f.mu.Unlock()
}

// FailRead arms err to be returned by the next Read.
func (f *ReadWriter) FailRead(err error) {
	f.mu.Lock()
	f.readErr = err
	f.mu.Unlock()
}

// FailReadAfter arms err to be returned by the Read that comes after n
// more bytes have been read. Reads until then return no more than the
// bytes left, so exactly n bytes are delivered before the error. With n
// zero the next Read fails; a nil err disarms it.
//
// Once it fires the fault is sticky, as a connection reset is: every
// later Read returns err too, until [ReadWriter.Reset] or another
// FailReadAfter. A one-shot error on a stream that is still open is not a
// fault a real connection has, and it hangs readers that drop an error
// arriving with partial data: bufio.Reader.ReadLine returns a partial
// line with a nil error, and its next Read would wait on the live stream.
//
// This is the fault FailRead cannot place. A protocol reads a preamble —
// an HTTP upgrade response, a TLS handshake, a length prefix — before
// the reply that matters, and FailRead fails the preamble's read. The
// failure that breaks retries is the lost reply to a request the peer
// has already acted on: a resume token rotated, a write committed, a
// lock granted. Failing the read after the preamble leaves the peer
// committed and the caller unaware.
func (f *ReadWriter) FailReadAfter(n int, err error) {
	f.mu.Lock()
	f.after, f.afterErr = max(n, 0), err
	f.afterGen++
	f.mu.Unlock()
}

// FailWrite arms err to be returned by the next Write.
func (f *ReadWriter) FailWrite(err error) {
	f.mu.Lock()
	f.writeErr = err
	f.mu.Unlock()
}

// ShortWrite arms the next Write to pass only the first n bytes of its
// argument to RW and then return err, the partial write a filesystem
// reports when it runs out of space or is interrupted mid-record.
//
// This is the shape [ReadWriter.FailWrite] cannot express. FailWrite
// returns no bytes written, so a caller that retries repeats the whole
// record; a short write leaves a prefix on the medium, so a caller that
// retries the whole record duplicates that prefix, and one that retries
// only the remainder depends on having counted correctly. Records that
// survive a crash only as a prefix are the durability bug class write-
// ahead logs are made of.
//
// A negative n is treated as zero, and an n past the write's length is
// the whole write, which makes err a trailing error on a complete
// write — also a real outcome. A nil err is [io.ErrShortWrite] when the
// write is short, since a Write that returns fewer bytes than it was
// given must return an error, and none when it is whole.
func (f *ReadWriter) ShortWrite(n int, err error) {
	f.mu.Lock()
	f.short, f.shortN, f.shortErr = true, max(n, 0), err
	f.mu.Unlock()
}

// Drop arms the next n Writes to be silently discarded.
//
// A dropped write reported as success is the endpoint lying about
// durability. Against an oracle that requires written data to survive,
// that is a guaranteed failure rather than a discovered one, so a drop
// belongs in a model whose contract permits acknowledged data to
// vanish. It is a real fault for a lossy transport and a vacuous one
// for a log that promises otherwise.
func (f *ReadWriter) Drop(n int) {
	f.mu.Lock()
	f.drop = n
	f.mu.Unlock()
}

// FailReadOp returns an op that arms the ReadWriter selected by get
// with one of errs on its next Read. It panics if errs is empty.
func FailReadOp[S any](name string, get func(S) *ReadWriter, errs ...error) fuzztape.Op[S] {
	mustErrs(errs)
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			get(s).FailRead(fuzztape.Pick(t.Tape, errs))
		},
	}
}

// FailReadAfterOp returns an op that arms the ReadWriter selected by get
// to fail with one of errs after delivering 0 to max more bytes. Both the
// byte count and the error come off the tape, so a shrunk failure names
// the read that was cut and where. It panics if errs is empty, or if max
// is negative or [math.MaxInt].
func FailReadAfterOp[S any](name string, get func(S) *ReadWriter, max int, errs ...error) fuzztape.Op[S] {
	mustErrs(errs)
	if max < 0 {
		panic("faults: FailReadAfterOp with negative max")
	}
	if max == math.MaxInt {
		panic("faults: FailReadAfterOp with max == math.MaxInt")
	}
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			get(s).FailReadAfter(t.IntN(max+1), fuzztape.Pick(t.Tape, errs))
		},
	}
}

// FailWriteOp returns an op that arms the ReadWriter selected by get
// with one of errs on its next Write. It panics if errs is empty.
func FailWriteOp[S any](name string, get func(S) *ReadWriter, errs ...error) fuzztape.Op[S] {
	mustErrs(errs)
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			get(s).FailWrite(fuzztape.Pick(t.Tape, errs))
		},
	}
}

// DropOp returns an op that arms the ReadWriter selected by get to
// silently discard its next 1 to max Writes. It panics if max <= 0.
func DropOp[S any](name string, get func(S) *ReadWriter, max int) fuzztape.Op[S] {
	if max <= 0 {
		panic("faults: DropOp with non-positive max")
	}
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			get(s).Drop(1 + t.IntN(max))
		},
	}
}

// ShortWriteOp returns an op that arms the ReadWriter selected by get to
// pass a prefix of 0 to max bytes of its next Write to the wrapped
// endpoint and then return one of errs. Both the prefix length and the
// error come off the tape, so a shrunk failure names the record that was
// torn and where. With no errs the error is nil, which
// [ReadWriter.ShortWrite] reports as [io.ErrShortWrite] when the write
// is short and as no error when it is whole. It panics if max is
// negative or [math.MaxInt].
func ShortWriteOp[S any](name string, get func(S) *ReadWriter, max int, errs ...error) fuzztape.Op[S] {
	if len(errs) == 0 {
		errs = []error{nil}
	}
	if max < 0 {
		panic("faults: ShortWriteOp with negative max")
	}
	if max == math.MaxInt {
		panic("faults: ShortWriteOp with max == math.MaxInt")
	}
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			get(s).ShortWrite(t.IntN(max+1), fuzztape.Pick(t.Tape, errs))
		},
	}
}

// SleepOp returns an op that sleeps for up to max, exercising timeout
// paths. It is intended for machines with Bubble set, where the sleep
// advances virtual time and costs nothing.
func SleepOp[S any](name string, max time.Duration) fuzztape.Op[S] {
	nap := fuzztape.Duration(0, max)
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			time.Sleep(nap(t.Tape))
		},
	}
}

func mustErrs(errs []error) {
	if len(errs) == 0 {
		panic("faults: op constructed with no errors")
	}
}
