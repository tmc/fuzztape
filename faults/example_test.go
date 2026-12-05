package faults_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"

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
