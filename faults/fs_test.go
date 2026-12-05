package faults_test

import (
	"errors"
	"io"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/faults"
)

func sampleMapFS() fstest.MapFS {
	return fstest.MapFS{
		"hello.txt":     {Data: []byte("hello world")},
		"dir/a.txt":     {Data: []byte("aaa")},
		"dir/b.txt":     {Data: []byte("bbb")},
		"dir/c.txt":     {Data: []byte("ccc")},
		"dir/sub/d.txt": {Data: []byte("ddd")},
	}
}

func TestFSTestFS(t *testing.T) {
	fsys := faults.NewFS(sampleMapFS())
	if err := fstest.TestFS(fsys, "hello.txt", "dir/a.txt", "dir/b.txt", "dir/c.txt", "dir/sub/d.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestFSFailOpen(t *testing.T) {
	fsys := faults.NewFS(sampleMapFS())
	fsys.FailOpen(errInjected)
	if _, err := fsys.Open("hello.txt"); !errors.Is(err, errInjected) {
		t.Fatalf("first Open err = %v, want %v", err, errInjected)
	}
	f, err := fsys.Open("hello.txt")
	if err != nil {
		t.Fatalf("second Open err = %v; fault not disarmed", err)
	}
	f.Close()
}

func TestFSFailReadAndShortRead(t *testing.T) {
	fsys := faults.NewFS(sampleMapFS())
	f, err := fsys.Open("hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	fsys.FailRead(errInjected)
	buf := make([]byte, 16)
	if _, err := f.Read(buf); !errors.Is(err, errInjected) {
		t.Fatalf("first Read err = %v, want %v", err, errInjected)
	}

	fsys.ShortRead(3)
	n, err := f.Read(buf)
	if err != nil || n != 3 || string(buf[:n]) != "hel" {
		t.Fatalf("ShortRead = (%d, %q, %v), want (3, %q, nil)", n, buf[:n], err, "hel")
	}

	rest, err := io.ReadAll(f)
	if err != nil || string(rest) != "lo world" {
		t.Fatalf("remaining ReadAll = (%q, %v), want (%q, nil)", rest, err, "lo world")
	}
}

func TestFSFailReadDir(t *testing.T) {
	fsys := faults.NewFS(sampleMapFS())

	// Immediate failure (after == 0) via fs.ReadDirFS.
	fsys.FailReadDir(0, errInjected)
	if entries, err := fsys.ReadDir("dir"); !errors.Is(err, errInjected) || len(entries) != 0 {
		t.Fatalf("ReadDir(0) = (%d entries, %v), want (0, %v)", len(entries), err, errInjected)
	}

	// Mid-ReadDir failure via fs.ReadDirFS.
	fsys.FailReadDir(2, errInjected)
	entries, err := fsys.ReadDir("dir")
	if !errors.Is(err, errInjected) || len(entries) != 2 {
		t.Fatalf("ReadDir(2) = (%d entries, %v), want (2, %v)", len(entries), err, errInjected)
	}

	// Mid-ReadDir failure via opened ReadDirFile.
	dirFile, err := fsys.Open("dir")
	if err != nil {
		t.Fatal(err)
	}
	defer dirFile.Close()
	rdf := dirFile.(fs.ReadDirFile)
	fsys.FailReadDir(1, errInjected)
	entries, err = rdf.ReadDir(-1)
	if !errors.Is(err, errInjected) || len(entries) != 1 {
		t.Fatalf("ReadDirFile.ReadDir(1) = (%d entries, %v), want (1, %v)", len(entries), err, errInjected)
	}
}

func TestFSReset(t *testing.T) {
	fsys := faults.NewFS(sampleMapFS())
	fsys.FailOpen(errInjected)
	fsys.FailRead(errInjected)
	fsys.ShortRead(1)
	fsys.FailReadDir(0, errInjected)
	fsys.Reset()

	if err := fstest.TestFS(fsys, "hello.txt", "dir/a.txt"); err != nil {
		t.Fatalf("after Reset, TestFS failed: %v", err)
	}
}

func TestFSOp(t *testing.T) {
	type state struct{ fsys *faults.FS }
	var sawOpenErr, sawReadErr, sawShortRead, sawReadDirErr bool

	m := fuzztape.Machine[*state]{
		Init: func(*fuzztape.T) *state {
			return &state{fsys: faults.NewFS(sampleMapFS())}
		},
		Ops: []fuzztape.Op[*state]{
			faults.FSOp("fs-fault", func(s *state) *faults.FS { return s.fsys }, errInjected),
			{Name: "exercise", Apply: func(_ *fuzztape.T, s *state) {
				f, err := s.fsys.Open("hello.txt")
				if errors.Is(err, errInjected) {
					sawOpenErr = true
					return
				}
				if err != nil {
					return
				}
				defer f.Close()
				buf := make([]byte, 11)
				n, rerr := f.Read(buf)
				if errors.Is(rerr, errInjected) {
					sawReadErr = true
				} else if rerr == nil && n < len(buf) {
					sawShortRead = true
				}
				if _, derr := s.fsys.ReadDir("dir"); errors.Is(derr, errInjected) {
					sawReadDirErr = true
				}
			}},
		},
		MaxOps: 12,
	}

	for seed := range byte(64) {
		m.Exec([]byte{0, seed, 0, 1, 0, seed + 1, 0, 1, 0, seed + 2, 0, 1})
	}
	if !sawOpenErr || !sawReadErr || !sawShortRead || !sawReadDirErr {
		t.Fatalf("FSOp coverage: open=%v read=%v short=%v readdir=%v",
			sawOpenErr, sawReadErr, sawShortRead, sawReadDirErr)
	}
}
