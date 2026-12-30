package faults_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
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

// ConnOp can drive a stateful Machine to find a short-read framing bug.
// Here readFrame reads a 2-byte length-prefixed message with a single
// Read call, assuming one Read returns a complete frame. ConnOp's
// FailReadAfter splits the reply mid-frame with a nil error on the first
// Read, so the client silently returns a truncated payload, and Run
// shrinks the failure to two ops.
func ExampleConn_shortReadFraming() {
	encodeFrame := func(msg string) []byte {
		b := make([]byte, 2+len(msg))
		binary.BigEndian.PutUint16(b[:2], uint16(len(msg)))
		copy(b[2:], msg)
		return b
	}
	// Buggy client: assumes one Read returns the whole length-prefixed frame.
	readFrame := func(c net.Conn) (string, error) {
		buf := make([]byte, 64)
		n, err := c.Read(buf)
		if err != nil {
			return "", err
		}
		if n < 2 {
			return "", io.ErrUnexpectedEOF
		}
		want := int(binary.BigEndian.Uint16(buf[:2]))
		body := buf[2:n]
		if len(body) > want {
			body = body[:want]
		}
		return string(body), nil
	}

	type state struct {
		conn   *faults.Conn
		server net.Conn
		busy   bool
	}
	out := runExampleExpectFail("ConnFraming", func(t *testing.T) {
		t.Chdir(t.TempDir())
		fuzztape.Machine[*state]{
			Init: func(t *fuzztape.T) *state {
				client, server := net.Pipe()
				s := &state{conn: faults.NewConn(client), server: server}
				t.Cleanup(func() {
					_ = client.Close()
					_ = server.Close()
				})
				return s
			},
			Ops: []fuzztape.Op[*state]{
				faults.ConnOp("fault", func(s *state) *faults.Conn { return s.conn }, io.ErrUnexpectedEOF),
				{
					Name: "recv",
					When: func(s *state) bool { return !s.busy },
					Apply: func(t *fuzztape.T, s *state) {
						const payload = "hello world"
						done := make(chan struct{})
						go func() {
							defer close(done)
							_, _ = s.server.Write(encodeFrame(payload))
						}()
						got, err := readFrame(s.conn)
						if err == nil && got == payload {
							<-done
							return
						}
						// The server may still be blocked writing the rest
						// of the frame: stop receiving, and unblock it at the end.
						s.busy = true
						t.Cleanup(func() {
							_ = s.server.Close()
							<-done
						})
						if err == nil {
							t.Fatalf("truncated frame: got %q, want %q", got, payload)
						}
					},
				},
			},
			MaxOps: 8,
		}.Run(t, 200)
	}, "-fuzztape.seed=1")

	// Print the shrunk failing input's ops and the failure from the draws
	// report.
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "op ") || strings.HasPrefix(line, "failure:") {
			fmt.Println(line)
		}
	}
	// Output:
	// op 0 fault
	// op 1 recv (failed)
	// failure: apply: truncated frame: got "", want "hello world"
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

func runExampleExpectFail(name string, f func(*testing.T), args ...string) string {
	if exampleT != nil {
		f(exampleT)
		return ""
	}
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestDocExample$", "-test.v"}, args...)...)
	cmd.Env = append(os.Environ(), "FUZZTAPE_EXAMPLE="+name)
	out, err := cmd.CombinedOutput()
	if err == nil {
		panic(fmt.Sprintf("example %s unexpectedly passed:\n%s", name, out))
	}
	return string(out)
}

var exampleT *testing.T

var docExamples = map[string]func(){
	"ConnFraming": ExampleConn_shortReadFraming,
}

func TestDocExample(t *testing.T) {
	f := docExamples[os.Getenv("FUZZTAPE_EXAMPLE")]
	if f == nil {
		t.Skip("runs an example's body in a child process")
	}
	exampleT = t
	defer func() { exampleT = nil }()
	f()
}

// After a device fault, all later calls fail until the device is reset.
func ExamplePoint() {
	var launch faults.Point
	launch.Fail(1, errors.New("device fault"), true)
	for range 3 {
		fmt.Println(launch.Check())
	}
	launch.Disarm()
	fmt.Println(launch.Check(), launch.Calls())
	// Output:
	// <nil>
	// device fault
	// device fault
	// <nil> 4
}

// FailOp lets the tape choose which call fails and whether a retry succeeds.
func ExampleFailOp() {
	type device struct{ launch faults.Point }
	errOOM := errors.New("out of memory")
	errLost := errors.New("device lost")
	m := fuzztape.Machine[*device]{
		Init: func(*fuzztape.T) *device { return new(device) },
		Ops: []fuzztape.Op[*device]{
			faults.FailOp("fail", func(d *device) *faults.Point { return &d.launch }, 3, errOOM, errLost),
			{Name: "launch", Apply: func(_ *fuzztape.T, d *device) {
				fmt.Println(d.launch.Check())
			}},
		},
		MaxOps: 4,
	}
	// Arm the second error after one successful call, then launch three times.
	m.Exec([]byte{0, 1, 1, 1, 1, 1, 1})
	// Output:
	// <nil>
	// device lost
	// device lost
}
