package faults_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"testing/fstest"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/faults"
)

// ShortWriteOp arms a ReadWriter to pass a tape-chosen prefix to the
// underlying writer and then return an error, exercising torn-write paths.
func ExampleShortWriteOp() {
	type state struct {
		buf bytes.Buffer
		rw  *faults.ReadWriter
	}
	errFull := errors.New("disk full")
	m := fuzztape.Machine[*state]{
		Init: func(*fuzztape.T) *state {
			s := &state{}
			s.rw = &faults.ReadWriter{RW: &s.buf}
			return s
		},
		Ops: []fuzztape.Op[*state]{
			faults.ShortWriteOp("short", func(s *state) *faults.ReadWriter { return s.rw }, 4, errFull),
			{Name: "write", Apply: func(_ *fuzztape.T, s *state) {
				n, err := s.rw.Write([]byte("record"))
				fmt.Printf("wrote %d (%q), err=%v\n", n, s.buf.String(), err)
			}},
		},
		MaxOps: 2,
	}
	m.Exec([]byte{0, 3, 0, 1})
	// Output:
	// wrote 4 ("reco"), err=disk full
}

// FailReadAfterOp cuts a read stream at a tape-chosen byte, so a fault
// can land after a preamble instead of on the first read.
func ExampleFailReadAfterOp() {
	type state struct{ rw *faults.ReadWriter }
	errReset := errors.New("connection reset")
	m := fuzztape.Machine[*state]{
		Init: func(*fuzztape.T) *state {
			return &state{rw: &faults.ReadWriter{RW: bytes.NewBufferString("HTTP/1.1 101\r\n\r\nWELCOME")}}
		},
		Ops: []fuzztape.Op[*state]{
			faults.FailReadAfterOp("cut", func(s *state) *faults.ReadWriter { return s.rw }, 16, errReset),
			{Name: "read", Apply: func(_ *fuzztape.T, s *state) {
				b, err := io.ReadAll(s.rw)
				fmt.Printf("read %q, err=%v\n", b, err)
			}},
		},
		MaxOps: 2,
	}
	// Select cut, draw 16 (IntN's n-1 boundary), then select read.
	m.Exec([]byte{0, 2, 0, 1})
	// Output:
	// read "HTTP/1.1 101\r\n\r\n", err=connection reset
}

// A Conn wraps a net.Conn. Here a read times out as a real deadline
// would, and then a reply is cut after its first three bytes.
func ExampleConn() {
	client, server := net.Pipe()
	defer server.Close()
	c := faults.NewConn(client)
	defer c.Close()

	c.TimeoutRead()
	_, err := c.Read(make([]byte, 8))
	fmt.Println(err, errors.Is(err, os.ErrDeadlineExceeded))

	go server.Write([]byte("WELCOME\n"))
	c.FailReadAfter(3, io.ErrUnexpectedEOF)
	b, err := io.ReadAll(c)
	fmt.Printf("%q %v\n", b, err)
	// Output:
	// i/o timeout true
	// "WEL" unexpected EOF
}

// ConnOp draws a network fault from the tape: here the first op arms a
// read timeout, and the read that follows returns it.
func ExampleConnOp() {
	m := fuzztape.Machine[*faults.Conn]{
		Init: func(t *fuzztape.T) *faults.Conn {
			client, server := net.Pipe()
			t.Cleanup(func() { client.Close(); server.Close() })
			return faults.NewConn(client)
		},
		Ops: []fuzztape.Op[*faults.Conn]{
			faults.ConnOp("fault", func(c *faults.Conn) *faults.Conn { return c }, io.ErrUnexpectedEOF),
			{Name: "read", Apply: func(_ *fuzztape.T, c *faults.Conn) {
				_, err := c.Read(make([]byte, 1))
				fmt.Println("read:", err)
			}},
		},
		MaxOps: 2,
	}
	m.Exec([]byte{0, 0, 1})
	// Output:
	// read: i/o timeout
}

// An FS wraps an fs.FS. Here an Open fails once, and then a read is
// cut short.
func ExampleFS() {
	fsys := faults.NewFS(fstest.MapFS{"config": {Data: []byte("debug=true\n")}})

	fsys.FailOpen(fs.ErrPermission)
	_, err := fsys.Open("config")
	fmt.Println(err)

	f, _ := fsys.Open("config")
	defer f.Close()
	fsys.ShortRead(5)
	b := make([]byte, 64)
	n, err := f.Read(b)
	fmt.Printf("%q %v\n", b[:n], err)
	// Output:
	// permission denied
	// "debug" <nil>
}

// FSOp draws a file-system fault from the tape: here the first op arms
// an Open failure, and the load that follows reports it.
func ExampleFSOp() {
	type state struct{ fsys *faults.FS }
	m := fuzztape.Machine[*state]{
		Init: func(*fuzztape.T) *state {
			return &state{fsys: faults.NewFS(fstest.MapFS{"config": {Data: []byte("debug=true\n")}})}
		},
		Ops: []fuzztape.Op[*state]{
			faults.FSOp("fault", func(s *state) *faults.FS { return s.fsys }, fs.ErrPermission),
			{Name: "load", Apply: func(_ *fuzztape.T, s *state) {
				b, err := fs.ReadFile(s.fsys, "config")
				fmt.Printf("load: %q %v\n", b, err)
			}},
		},
		MaxOps: 2,
	}
	m.Exec([]byte{0, 0, 0, 1})
	// Output:
	// load: "" permission denied
}
