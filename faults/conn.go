package faults

import (
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/tmc/fuzztape"
)

// A Conn wraps a [net.Conn] with armed faults built on [ReadWriter],
// plus network-specific timeout and half-close faults. The zero value
// is not usable; use [NewConn].
//
// A read fault can leave the peer's reply partly unread. Over an
// unbuffered [net.Pipe], the peer's Write then blocks until one end is
// closed, so close both ends in [fuzztape.T.Cleanup], or use a real
// listener such as net.Listen("tcp", "127.0.0.1:0").
//
// Conn and its operations are experimental and may change or be removed.
type Conn struct {
	conn net.Conn
	rw   ReadWriter

	mu          sync.Mutex
	readClosed  bool
	writeClosed bool
}

// NewConn returns a Conn wrapping c with no faults armed.
// It panics if c is nil.
func NewConn(c net.Conn) *Conn {
	if c == nil {
		panic("faults: NewConn: nil net.Conn")
	}
	return &Conn{
		conn: c,
		rw:   ReadWriter{RW: c},
	}
}

// Read implements [net.Conn]. If the read side has been half-closed via
// [Conn.HalfCloseRead], Read returns [io.EOF].
func (c *Conn) Read(b []byte) (int, error) {
	c.mu.Lock()
	closed := c.readClosed
	c.mu.Unlock()
	if closed {
		return 0, io.EOF
	}
	return c.rw.Read(b)
}

// Write implements [net.Conn]. If the write side has been half-closed
// via [Conn.HalfCloseWrite], Write returns [net.ErrClosed].
func (c *Conn) Write(b []byte) (int, error) {
	c.mu.Lock()
	closed := c.writeClosed
	c.mu.Unlock()
	if closed {
		return 0, net.ErrClosed
	}
	return c.rw.Write(b)
}

// Close implements [net.Conn].
func (c *Conn) Close() error { return c.conn.Close() }

// LocalAddr implements [net.Conn].
func (c *Conn) LocalAddr() net.Addr { return c.conn.LocalAddr() }

// RemoteAddr implements [net.Conn].
func (c *Conn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

// SetDeadline implements [net.Conn].
func (c *Conn) SetDeadline(t time.Time) error { return c.conn.SetDeadline(t) }

// SetReadDeadline implements [net.Conn].
func (c *Conn) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

// SetWriteDeadline implements [net.Conn].
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

// Reset disarms every armed fault and clears any half-close state on c.
func (c *Conn) Reset() {
	c.rw.Reset()
	c.mu.Lock()
	c.readClosed = false
	c.writeClosed = false
	c.mu.Unlock()
}

// FailRead arms err to be returned by the next Read.
func (c *Conn) FailRead(err error) { c.rw.FailRead(err) }

// FailReadAfter arms err to be returned by the Read after n more bytes
// have been read, and by every Read after that, as a reset would be; see
// [ReadWriter.FailReadAfter].
func (c *Conn) FailReadAfter(n int, err error) { c.rw.FailReadAfter(n, err) }

// FailWrite arms err to be returned by the next Write.
func (c *Conn) FailWrite(err error) { c.rw.FailWrite(err) }

// ShortWrite arms the next Write to pass only the first n bytes to the
// underlying connection and return err.
func (c *Conn) ShortWrite(n int, err error) { c.rw.ShortWrite(n, err) }

// Drop arms the next n Writes to be silently discarded.
func (c *Conn) Drop(n int) { c.rw.Drop(n) }

// TimeoutRead arms the next Read to return [os.ErrDeadlineExceeded],
// the error a Read past its deadline reports: a [net.Error] whose
// Timeout method reports true.
func (c *Conn) TimeoutRead() { c.rw.FailRead(os.ErrDeadlineExceeded) }

// TimeoutWrite arms the next Write to return [os.ErrDeadlineExceeded],
// as a Write past its deadline does.
func (c *Conn) TimeoutWrite() { c.rw.FailWrite(os.ErrDeadlineExceeded) }

// HalfCloseRead simulates closing the read half of the connection so
// subsequent Read calls return [io.EOF] while Write continues to work,
// until [Conn.Reset] is called.
func (c *Conn) HalfCloseRead() {
	c.mu.Lock()
	c.readClosed = true
	c.mu.Unlock()
}

// HalfCloseWrite simulates closing the write half of the connection so
// subsequent Write calls return [net.ErrClosed] while Read continues to
// work, until [Conn.Reset] is called.
func (c *Conn) HalfCloseWrite() {
	c.mu.Lock()
	c.writeClosed = true
	c.mu.Unlock()
}

// ConnOp returns an op that arms the [Conn] selected by get with a
// network fault drawn from the tape: a read timeout, a write timeout,
// a read or write half-close, a partial write, or a FailReadAfter. It
// panics if errs is empty.
func ConnOp[S any](name string, get func(S) *Conn, errs ...error) fuzztape.Op[S] {
	mustErrs(errs)
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			conn := get(s)
			switch t.IntN(6) {
			case 0:
				conn.TimeoutRead()
			case 1:
				conn.TimeoutWrite()
			case 2:
				conn.HalfCloseRead()
			case 3:
				conn.HalfCloseWrite()
			case 4:
				conn.ShortWrite(t.IntN(16), fuzztape.Pick(t.Tape, errs))
			case 5:
				conn.FailReadAfter(t.IntN(16), fuzztape.Pick(t.Tape, errs))
			}
		},
	}
}
