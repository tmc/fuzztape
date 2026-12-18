package crashfs_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/crashfs"
)

func crashOp() fuzztape.Op[*crashfs.FS] {
	return fuzztape.Op[*crashfs.FS]{
		Name:  "crash",
		Apply: func(t *fuzztape.T, c *crashfs.FS) { c.Crash(t) },
	}
}

func TestCrashFSTestFS(t *testing.T) {
	cfs := crashfs.New()
	if err := cfs.MkdirAll("dir/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"hello.txt":     "hello world",
		"dir/a.txt":     "aaa",
		"dir/b.txt":     "bbb",
		"dir/sub/d.txt": "ddd",
	}
	for name, body := range files {
		f, err := cfs.OpenFile(name, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{".", "dir", "dir/sub"} {
		if err := cfs.SyncDir(dir); err != nil {
			t.Fatal(err)
		}
	}

	if err := fstest.TestFS(cfs, "hello.txt", "dir/a.txt", "dir/b.txt", "dir/sub/d.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestCrashFSSyncDurability(t *testing.T) {
	runCrash := func(cfs *crashfs.FS, tape []byte) {
		m := fuzztape.Machine[*crashfs.FS]{
			Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
			Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
			MaxOps: 1,
		}
		m.Exec(tape)
	}

	t.Run("synced file and dir survive all-drop crash", func(t *testing.T) {
		cfs := crashfs.New()
		f, err := cfs.OpenFile("durable.txt", os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("kept")); err != nil {
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := cfs.SyncDir("."); err != nil {
			t.Fatal(err)
		}

		// Second unsynced write should be dropped on all-zero tape.
		f2, err := cfs.OpenFile("durable.txt", os.O_RDWR|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f2.Write([]byte("-lost")); err != nil {
			t.Fatal(err)
		}
		_ = f2.Close()

		// Op 0 (crash), pending write outcome = 0 (drop).
		runCrash(cfs, []byte{0, 0})

		got, err := fs.ReadFile(cfs, "durable.txt")
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "kept" {
			t.Fatalf("got %q, want %q", got, "kept")
		}
	})

	t.Run("unsynced create lost without SyncDir even if file synced", func(t *testing.T) {
		cfs := crashfs.New()
		f, err := cfs.OpenFile("nodir.txt", os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte("data"))
		_ = f.Sync()
		_ = f.Close()

		// Op 0 (crash), pending pendingCreate outcome = 0 (drop).
		runCrash(cfs, []byte{0, 0})

		if _, err := cfs.Stat("nodir.txt"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Stat after unsynced create crash = %v, want ErrNotExist", err)
		}
	})
}

func TestCrashFSReorderedWrites(t *testing.T) {
	// Two unsynced writes, W1 at 0 and W2 at 4, over a durable base. The
	// tape crashes (op 0), drops W1 (0) and applies W2 (1) if it may.
	tests := []struct {
		name string
		base string
		want string
	}{
		// Overwrites survive out of order.
		{"overwrites", "AAAAAAAA", "AAAABBBB"},
		// Appends survive as a prefix: W2 goes with W1.
		{"appends", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfs := crashfs.New()
			f, err := cfs.OpenFile("log.bin", os.O_CREATE|os.O_RDWR, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte(tt.base)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := cfs.SyncDir("."); err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte("AAAA"), 0); err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte("BBBB"), 4); err != nil {
				t.Fatal(err)
			}
			m := fuzztape.Machine[*crashfs.FS]{
				Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
				Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
				MaxOps: 1,
			}
			m.Exec([]byte{0, 0, 1})

			got, err := fs.ReadFile(cfs, "log.bin")
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("after crash: got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCrashFSTruncateOrdersAppends(t *testing.T) {
	cfs := crashfs.New()
	f, err := cfs.OpenFile("log.bin", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("AAAAAAAA")); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := cfs.SyncDir("."); err != nil {
		t.Fatal(err)
	}
	// Truncate to 4, then append "BBBB" there: an append, as issued.
	if err := f.Truncate(4); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("BBBB"), 4); err != nil {
		t.Fatal(err)
	}
	// The tape crashes, drops the truncate (0) and would apply the write (1).
	m := fuzztape.Machine[*crashfs.FS]{
		Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
		Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
		MaxOps: 1,
	}
	m.Exec([]byte{0, 0, 1})
	got, err := fs.ReadFile(cfs, "log.bin")
	if err != nil {
		t.Fatal(err)
	}
	if want := "AAAAAAAA"; string(got) != want {
		t.Fatalf("after crash: got %q, want %q", got, want)
	}
}

func TestCrashFSTornWrite(t *testing.T) {
	cfs := crashfs.New()
	f, err := cfs.OpenFile("meta.bin", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("AAAAAAAA")); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := cfs.SyncDir("."); err != nil {
		t.Fatal(err)
	}

	// Unsynced overwrite with "BBBBBBBB".
	if _, err := f.WriteAt([]byte("BBBBBBBB"), 0); err != nil {
		t.Fatal(err)
	}

	// Drive Crash across small tape variations and confirm we observe a torn
	// prefix ("B...A...") that is neither all-A nor all-B.
	var sawTorn bool
	for tearByte := range byte(16) {
		// Fresh durable state + unsynced overwrite per probe.
		probe := crashfs.New()
		pf, _ := probe.OpenFile("meta.bin", os.O_CREATE|os.O_RDWR, 0o644)
		_, _ = pf.Write([]byte("AAAAAAAA"))
		_ = pf.Sync()
		_ = probe.SyncDir(".")
		_, _ = pf.WriteAt([]byte("BBBBBBBB"), 0)

		m := fuzztape.Machine[*crashfs.FS]{
			Init:   func(*fuzztape.T) *crashfs.FS { return probe },
			Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
			MaxOps: 1,
		}
		// op 0 (crash), write outcome = 2 (tear), tear prefix draw = tearByte.
		m.Exec([]byte{0, 2, tearByte})

		got, err := fs.ReadFile(probe, "meta.bin")
		if err != nil {
			t.Fatal(err)
		}
		s := string(got)
		if len(s) == 8 && strings.HasPrefix(s, "B") && strings.HasSuffix(s, "A") {
			sawTorn = true
			break
		}
	}
	if !sawTorn {
		t.Fatal("expected torn write producing mixed prefix+suffix, saw none")
	}
}

func TestCrashFSRenameAndSyncDir(t *testing.T) {
	setup := func(syncDir bool) *crashfs.FS {
		cfs := crashfs.New()
		f, _ := cfs.OpenFile("cfg", os.O_CREATE|os.O_RDWR, 0o644)
		_, _ = f.Write([]byte("v1"))
		_ = f.Sync()
		_ = f.Close()
		_ = cfs.SyncDir(".")

		tmp, _ := cfs.OpenFile("cfg.tmp", os.O_CREATE|os.O_RDWR, 0o644)
		_, _ = tmp.Write([]byte("v2"))
		_ = tmp.Sync()
		_ = tmp.Close()
		if err := cfs.Rename("cfg.tmp", "cfg"); err != nil {
			t.Fatal(err)
		}
		if syncDir {
			if err := cfs.SyncDir("."); err != nil {
				t.Fatal(err)
			}
		}
		return cfs
	}

	crashDropAll := func(cfs *crashfs.FS) {
		m := fuzztape.Machine[*crashfs.FS]{
			Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
			Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
			MaxOps: 1,
		}
		m.Exec([]byte{0, 0, 0, 0})
	}

	synced := setup(true)
	crashDropAll(synced)
	got, err := fs.ReadFile(synced, "cfg")
	if err != nil || string(got) != "v2" {
		t.Fatalf("synced rename after crash = (%q, %v), want (%q, nil)", got, err, "v2")
	}

	unsynced := setup(false)
	crashDropAll(unsynced)
	got, err = fs.ReadFile(unsynced, "cfg")
	if err != nil || string(got) != "v1" {
		t.Fatalf("unsynced rename after drop crash = (%q, %v), want (%q, nil)", got, err, "v1")
	}
}

func TestCrashFSSpaceLimit(t *testing.T) {
	t.Run("Write short write and full ENOSPC", func(t *testing.T) {
		cfs := crashfs.New()
		cfs.SetSpaceLimit(8)

		f, err := cfs.OpenFile("a", os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := f.Write([]byte("12345")); err != nil || n != 5 {
			t.Fatalf("Write within limit = (%d, %v), want (5, nil)", n, err)
		}
		// Remaining capacity is 3 bytes; writing 4 bytes must write 3 and return ENOSPC.
		n, err := f.Write([]byte("6789"))
		if n != 3 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("Write past limit = (%d, %v), want (3, ENOSPC)", n, err)
		}
		// Offset must have advanced to 8.
		pos, err := f.Seek(0, io.SeekCurrent)
		if err != nil || pos != 8 {
			t.Fatalf("Seek after short write = (%d, %v), want (8, nil)", pos, err)
		}
		// Disk is now full (avail == 0); next Write returns (0, ENOSPC).
		n, err = f.Write([]byte("x"))
		if n != 0 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("Write at full limit = (%d, %v), want (0, ENOSPC)", n, err)
		}
		// Truncate past limit returns ENOSPC without growing.
		if err := f.Truncate(10); !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("Truncate past limit err = %v, want ENOSPC", err)
		}
		// Sync must flush the 3-byte partial write so it survives a drop-all crash.
		if err := f.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := cfs.SyncDir("."); err != nil {
			t.Fatal(err)
		}
		got, err := fs.ReadFile(cfs, "a")
		if err != nil || string(got) != "12345678" {
			t.Fatalf("file after short Write = (%q, %v), want (%q, nil)", got, err, "12345678")
		}

		// After Reset, writes succeed again from offset 8.
		cfs.Reset()
		if n, err := f.Write([]byte("90")); err != nil || n != 2 {
			t.Fatalf("Write after Reset = (%d, %v), want (2, nil)", n, err)
		}
		got, err = fs.ReadFile(cfs, "a")
		if err != nil || string(got) != "1234567890" {
			t.Fatalf("file after Reset Write = (%q, %v), want (%q, nil)", got, err, "1234567890")
		}
	})

	t.Run("WriteAt short write and full ENOSPC", func(t *testing.T) {
		cfs := crashfs.New()
		cfs.SetSpaceLimit(6)

		f, err := cfs.OpenFile("b", os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := f.WriteAt([]byte("ab"), 0); err != nil || n != 2 {
			t.Fatalf("WriteAt within limit = (%d, %v), want (2, nil)", n, err)
		}
		// Overwrite starting at offset 1 (1 existing byte + 4 remaining = 5 bytes fit).
		n, err := f.WriteAt([]byte("BCDEFG"), 1)
		if n != 5 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("WriteAt crossing limit = (%d, %v), want (5, ENOSPC)", n, err)
		}
		got, err := fs.ReadFile(cfs, "b")
		if err != nil || string(got) != "aBCDEF" {
			t.Fatalf("file after short WriteAt = (%q, %v), want (%q, nil)", got, err, "aBCDEF")
		}
		// At full limit, WriteAt at EOF returns (0, ENOSPC).
		n, err = f.WriteAt([]byte("Z"), 6)
		if n != 0 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("WriteAt at full limit = (%d, %v), want (0, ENOSPC)", n, err)
		}
	})
}

func TestCrashFSFailNextAndReset(t *testing.T) {
	tests := []struct {
		op   string
		call func(cfs *crashfs.FS, f *crashfs.File) error
	}{
		{"open", func(cfs *crashfs.FS, _ *crashfs.File) error {
			_, err := cfs.Open("a")
			return err
		}},
		{"read", func(_ *crashfs.FS, f *crashfs.File) error {
			_, err := f.ReadAt(make([]byte, 1), 0)
			return err
		}},
		{"write", func(_ *crashfs.FS, f *crashfs.File) error {
			_, err := f.Write([]byte("x"))
			return err
		}},
		{"sync", func(_ *crashfs.FS, f *crashfs.File) error {
			return f.Sync()
		}},
		{"truncate", func(_ *crashfs.FS, f *crashfs.File) error {
			return f.Truncate(1)
		}},
		{"rename", func(cfs *crashfs.FS, _ *crashfs.File) error {
			return cfs.Rename("a", "b")
		}},
		{"remove", func(cfs *crashfs.FS, _ *crashfs.File) error {
			return cfs.Remove("a")
		}},
		{"mkdir", func(cfs *crashfs.FS, _ *crashfs.File) error {
			return cfs.MkdirAll("sub", 0o755)
		}},
		{"syncdir", func(cfs *crashfs.FS, _ *crashfs.File) error {
			return cfs.SyncDir(".")
		}},
		{"stat", func(cfs *crashfs.FS, _ *crashfs.File) error {
			_, err := cfs.Stat("a")
			return err
		}},
		{"readdir", func(cfs *crashfs.FS, _ *crashfs.File) error {
			_, err := cfs.ReadDir(".")
			return err
		}},
	}

	for _, tc := range tests {
		t.Run(tc.op, func(t *testing.T) {
			cfs := crashfs.New()
			f, err := cfs.OpenFile("a", os.O_CREATE|os.O_RDWR, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.Write([]byte("hello"))
			_ = f.Sync()
			_ = cfs.SyncDir(".")

			cfs.FailNext(tc.op, syscall.EIO)
			if err := tc.call(cfs, f); !errors.Is(err, syscall.EIO) {
				t.Fatalf("first %s err = %v, want EIO", tc.op, err)
			}
			// Second call must succeed (one-shot).
			if err := tc.call(cfs, f); err != nil {
				t.Fatalf("second %s err = %v, want nil", tc.op, err)
			}
		})
	}

	t.Run("wildcard and reset", func(t *testing.T) {
		cfs := crashfs.New()
		cfs.FailNext("", syscall.EIO)
		cfs.Reset()
		if _, err := cfs.Stat("."); err != nil {
			t.Fatalf("Stat after Reset err = %v", err)
		}
		cfs.FailNext("", syscall.EIO)
		if _, err := cfs.Stat("."); !errors.Is(err, syscall.EIO) {
			t.Fatalf("wildcard FailNext err = %v, want EIO", err)
		}
	})
}

func TestCrashFSInvalidatesOpenHandles(t *testing.T) {
	cfs := crashfs.New()
	f, err := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("hi"))
	_ = f.Sync()
	_ = cfs.SyncDir(".")

	m := fuzztape.Machine[*crashfs.FS]{
		Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
		Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
		MaxOps: 1,
	}
	m.Exec([]byte{0})

	if _, err := f.Read(make([]byte, 2)); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("Read after Crash err = %v, want ErrClosed", err)
	}
	if _, err := f.Write([]byte("x")); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("Write after Crash err = %v, want ErrClosed", err)
	}
	if err := f.Sync(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("Sync after Crash err = %v, want ErrClosed", err)
	}
	if err := f.Close(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("Close after Crash err = %v, want ErrClosed", err)
	}
}

func TestCrashFSDeterminism(t *testing.T) {
	run := func(tape []byte) []byte {
		cfs := crashfs.New()
		f, _ := cfs.OpenFile("d", os.O_CREATE|os.O_RDWR, 0o644)
		_, _ = f.Write([]byte("0123456789abcdef"))
		_ = f.Sync()
		_ = cfs.SyncDir(".")
		_, _ = f.WriteAt([]byte("XXXXXXXXXXXXXXXX"), 0)
		_, _ = f.WriteAt([]byte("YYYY"), 12)

		m := fuzztape.Machine[*crashfs.FS]{
			Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
			Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
			MaxOps: 1,
		}
		m.Exec(tape)
		b, _ := fs.ReadFile(cfs, "d")
		return b
	}

	tape := []byte{0, 2, 5, 1}
	first := run(tape)
	for range 10 {
		if got := run(tape); !bytes.Equal(got, first) {
			t.Fatalf("nondeterministic Crash: got %q, want %q", got, first)
		}
	}
}

func TestCrashFSConcurrency(t *testing.T) {
	cfs := crashfs.New()
	f, err := cfs.OpenFile("shared", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("initial"))
	_ = f.Sync()
	_ = cfs.SyncDir(".")

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				fh, err := cfs.OpenFile("shared", os.O_RDWR, 0o644)
				if err != nil {
					continue
				}
				_, _ = fh.WriteAt([]byte(fmt.Sprintf("%d-%d", id, i)), 0)
				_, _ = fh.ReadAt(make([]byte, 8), 0)
				_ = fh.Sync()
				_ = fh.Close()
			}
		}(g)
	}
	wg.Wait()
}

// --- Proving Case 1: Dual-meta-page KV store (bbolt F-18 torn-meta class) ---

const (
	metaPageSize = 64
	metaMagic    = 0x4D455441 // "META"
)

type metaPage struct {
	txid  uint64
	value uint64
}

func encodeMetaPage(m metaPage) []byte {
	buf := make([]byte, metaPageSize)
	binary.LittleEndian.PutUint32(buf[0:4], metaMagic)
	binary.LittleEndian.PutUint64(buf[4:12], m.txid)
	binary.LittleEndian.PutUint64(buf[12:20], m.value)
	sum := crc32.ChecksumIEEE(buf[0:20])
	binary.LittleEndian.PutUint32(buf[20:24], sum)
	return buf
}

func decodeMetaPage(buf []byte) (metaPage, error) {
	if len(buf) < metaPageSize {
		return metaPage{}, errors.New("short meta page")
	}
	if binary.LittleEndian.Uint32(buf[0:4]) != metaMagic {
		return metaPage{}, errors.New("bad meta magic")
	}
	gotSum := binary.LittleEndian.Uint32(buf[20:24])
	wantSum := crc32.ChecksumIEEE(buf[0:20])
	if gotSum != wantSum {
		return metaPage{}, errors.New("meta checksum mismatch")
	}
	return metaPage{
		txid:  binary.LittleEndian.Uint64(buf[4:12]),
		value: binary.LittleEndian.Uint64(buf[12:20]),
	}, nil
}

type dualMetaStore struct {
	cfs             *crashfs.FS
	f               *crashfs.File
	strictCheckBoth bool // true = buggy twin (bbolt Tx.Check F-18); false = fixed twin
	txid            uint64
	committedVal    uint64
	inflightVal     uint64
	hasInflight     bool
}

func newDualMetaStore(strictCheckBoth bool) *dualMetaStore {
	cfs := crashfs.New()
	f, err := cfs.OpenFile("db.dat", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		panic(err)
	}
	// Seed both meta pages durably (txid 0 and txid 1, value 0).
	_, _ = f.WriteAt(encodeMetaPage(metaPage{txid: 0, value: 0}), 0)
	_, _ = f.WriteAt(encodeMetaPage(metaPage{txid: 1, value: 0}), metaPageSize)
	_ = f.Sync()
	_ = cfs.SyncDir(".")
	return &dualMetaStore{
		cfs:             cfs,
		f:               f,
		strictCheckBoth: strictCheckBoth,
		txid:            1,
	}
}

// beginWrite writes the next meta page to the inactive slot WITHOUT syncing yet,
// exposing the real pwrite-before-fsync power-cut window.
func (s *dualMetaStore) beginWrite(val uint64) {
	nextTxID := s.txid + 1
	slot := int64(nextTxID%2) * metaPageSize
	_, _ = s.f.WriteAt(encodeMetaPage(metaPage{txid: nextTxID, value: val}), slot)
	s.inflightVal = val
	s.hasInflight = true
}

// commit flushes the pending meta page write and advances committed state.
func (s *dualMetaStore) commit() {
	if !s.hasInflight {
		return
	}
	if err := s.f.Sync(); err == nil {
		s.txid++
		s.committedVal = s.inflightVal
		s.hasInflight = false
	}
}

// reopenAndCheck reopens db.dat after a crash and validates meta pages.
func (s *dualMetaStore) reopenAndCheck(t *fuzztape.T) {
	f, err := s.cfs.OpenFile("db.dat", os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("reopen db.dat: %v", err)
	}
	s.f = f

	var p0, p1 [metaPageSize]byte
	if _, err := f.ReadAt(p0[:], 0); err != nil {
		t.Fatalf("read meta0: %v", err)
	}
	if _, err := f.ReadAt(p1[:], metaPageSize); err != nil {
		t.Fatalf("read meta1: %v", err)
	}

	m0, err0 := decodeMetaPage(p0[:])
	m1, err1 := decodeMetaPage(p1[:])

	if s.strictCheckBoth {
		// Buggy twin (mirrors bbolt Tx.Check F-18): fails if EITHER meta page
		// is torn, even though the other meta page is valid and intact.
		if err0 != nil {
			t.Fatalf("strict check failed on meta0: %v", err0)
		}
		if err1 != nil {
			t.Fatalf("strict check failed on meta1: %v", err1)
		}
	}

	// Fixed recovery: pick the highest valid checksummed meta page.
	var active metaPage
	switch {
	case err0 == nil && err1 == nil:
		if m1.txid >= m0.txid {
			active = m1
		} else {
			active = m0
		}
	case err0 == nil:
		active = m0
	case err1 == nil:
		active = m1
	default:
		t.Fatalf("both meta pages corrupt: meta0=%v meta1=%v", err0, err1)
	}

	// Verify recovered value is either last committed or the in-flight write.
	validVal := active.value == s.committedVal || (s.hasInflight && active.value == s.inflightVal)
	if !validVal {
		t.Fatalf("recovered impossible value %d (committed=%d inflight=%d hasInflight=%v)",
			active.value, s.committedVal, s.inflightVal, s.hasInflight)
	}
	s.txid = active.txid
	s.committedVal = active.value
	s.hasInflight = false
}

func dualMetaMachine(strictCheckBoth bool) fuzztape.Machine[*dualMetaStore] {
	return fuzztape.Machine[*dualMetaStore]{
		Init: func(*fuzztape.T) *dualMetaStore {
			return newDualMetaStore(strictCheckBoth)
		},
		Ops: []fuzztape.Op[*dualMetaStore]{
			{
				Name: "write_meta",
				When: func(s *dualMetaStore) bool { return !s.hasInflight },
				Apply: func(t *fuzztape.T, s *dualMetaStore) {
					s.beginWrite(uint64(1 + t.IntN(100)))
				},
			},
			{
				Name: "sync_commit",
				When: func(s *dualMetaStore) bool { return s.hasInflight },
				Apply: func(_ *fuzztape.T, s *dualMetaStore) {
					s.commit()
				},
			},
			{
				Name: "crash_reopen",
				Apply: func(t *fuzztape.T, s *dualMetaStore) {
					s.cfs.Crash(t)
					s.reopenAndCheck(t)
				},
			},
		},
		MaxOps: 16,
	}
}

func TestCrashFSDualMetaFixed(t *testing.T) {
	dualMetaMachine(false).Run(t, 200)
}

func TestCrashFSDualMetaBuggyCanary(t *testing.T) {
	if os.Getenv("FUZZTAPE_CRASHFS_CANARY") != "dualmeta" {
		t.Skip("canary child test; run via TestCrashFSDualMetaBuggyFindsAndShrinks")
	}
	t.Chdir(t.TempDir())
	dualMetaMachine(true).Run(t, 200)
}

func TestCrashFSDualMetaBuggyFindsAndShrinks(t *testing.T) {
	out := runCanaryExpectFail(t, "TestCrashFSDualMetaBuggyCanary", "dualmeta", "-fuzztape.seed=1")
	if !strings.Contains(out, "strict check failed on meta") {
		t.Fatalf("expected torn-meta failure, got:\n%s", out)
	}
	if !strings.Contains(out, "shrunk failing input") {
		t.Fatalf("expected shrunk failing input in output, got:\n%s", out)
	}
	t.Logf("dual-meta buggy twin found & shrunk:\n%s", extractShrinkSummary(out))
}

// --- Proving Case 2: Atomic config rename missing SyncDir ---

type configStore struct {
	cfs     *crashfs.FS
	syncDir bool // false = buggy twin (omits SyncDir); true = fixed twin
	acked   string
}

func configStoreMachine(syncDir bool) fuzztape.Machine[*configStore] {
	return fuzztape.Machine[*configStore]{
		Init: func(*fuzztape.T) *configStore {
			cfs := crashfs.New()
			f, _ := cfs.OpenFile("cfg", os.O_CREATE|os.O_RDWR, 0o644)
			_, _ = f.Write([]byte("init"))
			_ = f.Sync()
			_ = f.Close()
			_ = cfs.SyncDir(".")
			return &configStore{cfs: cfs, syncDir: syncDir, acked: "init"}
		},
		Ops: []fuzztape.Op[*configStore]{
			{
				Name: "update",
				Apply: func(t *fuzztape.T, s *configStore) {
					val := fmt.Sprintf("v%d", 1+t.IntN(16))
					tmp, err := s.cfs.OpenFile("cfg.tmp", os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
					if err != nil {
						t.Fatalf("open tmp: %v", err)
					}
					if _, err := tmp.Write([]byte(val)); err != nil {
						t.Fatalf("write tmp: %v", err)
					}
					if err := tmp.Sync(); err != nil {
						t.Fatalf("sync tmp: %v", err)
					}
					_ = tmp.Close()
					if err := s.cfs.Rename("cfg.tmp", "cfg"); err != nil {
						t.Fatalf("rename: %v", err)
					}
					if s.syncDir {
						if err := s.cfs.SyncDir("."); err != nil {
							t.Fatalf("syncdir: %v", err)
						}
					}
					s.acked = val
				},
			},
			{
				Name: "crash_check",
				Apply: func(t *fuzztape.T, s *configStore) {
					s.cfs.Crash(t)
					got, err := fs.ReadFile(s.cfs, "cfg")
					if err != nil {
						t.Fatalf("read cfg after crash: %v", err)
					}
					if string(got) != s.acked {
						t.Fatalf("lost acknowledged config: got %q, want %q", got, s.acked)
					}
				},
			},
		},
		MaxOps: 12,
	}
}

func TestCrashFSConfigRenameFixed(t *testing.T) {
	configStoreMachine(true).Run(t, 200)
}

func TestCrashFSConfigRenameBuggyCanary(t *testing.T) {
	if os.Getenv("FUZZTAPE_CRASHFS_CANARY") != "rename" {
		t.Skip("canary child test; run via TestCrashFSConfigRenameBuggyFindsAndShrinks")
	}
	t.Chdir(t.TempDir())
	configStoreMachine(false).Run(t, 200)
}

func TestCrashFSConfigRenameBuggyFindsAndShrinks(t *testing.T) {
	out := runCanaryExpectFail(t, "TestCrashFSConfigRenameBuggyCanary", "rename", "-fuzztape.seed=1")
	if !strings.Contains(out, "lost acknowledged config") {
		t.Fatalf("expected lost-config failure, got:\n%s", out)
	}
	if !strings.Contains(out, "shrunk failing input") {
		t.Fatalf("expected shrunk failing input in output, got:\n%s", out)
	}
	t.Logf("rename-without-SyncDir buggy twin found & shrunk:\n%s", extractShrinkSummary(out))
}

func runCanaryExpectFail(t *testing.T, testName, canary string, extraArgs ...string) string {
	t.Helper()
	args := append([]string{"-test.run=^" + testName + "$", "-test.v"}, extraArgs...)
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "FUZZTAPE_CRASHFS_CANARY="+canary)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("canary %s unexpectedly passed:\n%s", testName, out)
	}
	return string(out)
}

func extractShrinkSummary(out string) string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		trim := strings.TrimSpace(line)
		if strings.Contains(trim, "shrunk failing input") ||
			strings.Contains(trim, "op sequence") ||
			strings.HasPrefix(trim, "0:") ||
			strings.HasPrefix(trim, "1:") ||
			strings.HasPrefix(trim, "2:") ||
			strings.HasPrefix(trim, "op ") ||
			strings.HasPrefix(trim, "failure:") ||
			strings.Contains(trim, "replay:") {
			lines = append(lines, trim)
		}
	}
	return strings.Join(lines, "\n")
}

// The first write or truncate sets the size seen by the second write.
// Losing it must not let that overwrite restore bytes past the surviving
// EOF. A last write to another file checks both isolation and draw order.
func TestCrashFSOverwriteAfterCut(t *testing.T) {
	for _, tt := range []struct {
		name     string
		base     string
		truncate bool
		off      int64
		tape     []byte
		want     string
	}{
		{"dropped append", "", false, 4, []byte{0, 0, 1, 1}, ""},
		{"torn append", "", false, 1, []byte{0, 2, 1, 1, 1}, "AB"},
		{"lost truncate", "xx", true, 1, []byte{0, 0, 1, 1}, "xB"},
		{"crossing EOF", "xxxxxx", false, 4, []byte{0, 0, 1, 1}, "xxxxBB"},
		{"torn overwrite", "xxxxxx", false, 4, []byte{0, 0, 2, 2, 1}, "xxxxBB"},
		{"in bounds", "xxxxxxxx", false, 4, []byte{0, 0, 1, 1}, "xxxxBBBB"},
		{"later append skipped", "", false, 8, []byte{0, 0, 1}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := crashfs.New()
			create := func(name, base string) *crashfs.File {
				t.Helper()
				f, err := c.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o644)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.Write([]byte(base)); err != nil {
					t.Fatal(err)
				}
				if err := f.Sync(); err != nil {
					t.Fatal(err)
				}
				return f
			}
			f := create("log", tt.base)
			other := create("other", "")
			if err := c.SyncDir("."); err != nil {
				t.Fatal(err)
			}
			if tt.truncate {
				if err := f.Truncate(8); err != nil {
					t.Fatal(err)
				}
			} else if _, err := f.WriteAt([]byte("AAAAAAAA"), 0); err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte("BBBB"), tt.off); err != nil {
				t.Fatal(err)
			}
			if _, err := other.Write([]byte("C")); err != nil {
				t.Fatal(err)
			}
			m := fuzztape.Machine[*crashfs.FS]{
				Init:   func(*fuzztape.T) *crashfs.FS { return c },
				Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
				MaxOps: 1,
			}
			r := m.Exec(append(tt.tape, 0)) // leave a sentinel unread
			if r.Failure != nil || len(r.Splits) != 2 || r.Splits[1] != len(tt.tape) {
				t.Fatalf("crash: failure %v, splits %v, want [0 %d]", r.Failure, r.Splits, len(tt.tape))
			}
			t.Logf("tape %x splits %v", tt.tape, r.Splits)
			for name, want := range map[string]string{"log": tt.want, "other": "C"} {
				got, err := fs.ReadFile(c, name)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Errorf("%s after crash = %q, want %q", name, got, want)
				}
			}
		})
	}
}

// TestCrashFSSyncDirOrder checks that a directory entry made durable by
// SyncDir survives a crash only along with the entries of the directories
// above it, whatever order the directories are synced in, and that
// syncing a directory does not make its own entry in its parent durable.
func TestCrashFSSyncDirOrder(t *testing.T) {
	mkdir := func(name string) func(*testing.T, *crashfs.FS) {
		return func(t *testing.T, c *crashfs.FS) {
			if err := c.MkdirAll(name, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	syncDir := func(names ...string) func(*testing.T, *crashfs.FS) {
		return func(t *testing.T, c *crashfs.FS) {
			for _, name := range names {
				if err := c.SyncDir(name); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	create := func(name, body string) func(*testing.T, *crashfs.FS) {
		return func(t *testing.T, c *crashfs.FS) {
			f, err := c.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	rename := func(from, to string) func(*testing.T, *crashfs.FS) {
		return func(t *testing.T, c *crashfs.FS) {
			if err := c.Rename(from, to); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(name string) func(*testing.T, *crashfs.FS) {
		return func(t *testing.T, c *crashfs.FS) {
			if err := c.Remove(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	tests := []struct {
		name    string
		steps   []func(*testing.T, *crashfs.FS)
		tape    []byte            // after the byte choosing the crash op
		exist   map[string]string // path to file contents, "" for a directory
		missing []string
	}{
		{
			name:  "child synced before parents",
			steps: []func(*testing.T, *crashfs.FS){mkdir("a/b"), syncDir("a/b", "a", ".")},
			exist: map[string]string{"a": "", "a/b": ""},
		},
		{
			name:  "parents synced before child",
			steps: []func(*testing.T, *crashfs.FS){mkdir("a/b"), syncDir(".", "a", "a/b")},
			exist: map[string]string{"a": "", "a/b": ""},
		},
		{
			name:    "own entry needs parent sync",
			steps:   []func(*testing.T, *crashfs.FS){mkdir("a"), syncDir("a")},
			missing: []string{"a"},
		},
		{
			name:    "synced child lost with unsynced parent",
			steps:   []func(*testing.T, *crashfs.FS){mkdir("a/b"), syncDir("a")},
			missing: []string{"a", "a/b"},
		},
		{
			name:  "synced child kept with surviving parent",
			steps: []func(*testing.T, *crashfs.FS){mkdir("a/b"), syncDir("a")},
			tape:  []byte{1}, // keep the entry a; a/b draws nothing
			exist: map[string]string{"a": "", "a/b": ""},
		},
		{
			name: "rename synced at target first",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("src/x", "ok"), rename("src/x", "dst/y"), syncDir("dst", "src"),
			},
			exist:   map[string]string{"dst/y": "ok"},
			missing: []string{"src/x"},
		},
		{
			name: "rename synced at source first",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("src/x", "ok"), rename("src/x", "dst/y"), syncDir("src", "dst"),
			},
			exist:   map[string]string{"dst/y": "ok"},
			missing: []string{"src/x"},
		},
		{
			name: "rename synced at target only",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("src/x", "ok"), rename("src/x", "dst/y"), syncDir("dst"),
			},
			exist:   map[string]string{"dst/y": "ok"},
			missing: []string{"src/x"},
		},
		{
			name: "renames synced at final target only",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("mid"), mkdir("dst"), syncDir("."),
				create("src/x", "ok"), rename("src/x", "mid/x"), rename("mid/x", "dst/y"),
				syncDir("dst"),
			},
			exist:   map[string]string{"dst/y": "ok"},
			missing: []string{"src/x", "mid/x"},
		},
		{
			name: "unsynced create kept with rename synced at target",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("src/x", "ok"), rename("src/x", "dst/y"), syncDir("dst"),
			},
			tape:    []byte{1}, // a create the rename made durable draws nothing
			exist:   map[string]string{"dst/y": "ok"},
			missing: []string{"src/x"},
		},
		{
			name: "file created under directories synced first",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("a/d"), create("a/d/f", "ok"), syncDir("a/d", "a", "."),
			},
			exist: map[string]string{"a/d/f": "ok"},
		},
		{
			name: "remove after rename synced at target first",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("src/x", "ok"), rename("src/x", "dst/y"), remove("dst/y"),
				syncDir("dst", "src"),
			},
			missing: []string{"src/x", "dst/y"},
		},
		{
			name: "create after rename synced at target first",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("src/x", "old"), rename("src/x", "dst/y"), remove("dst/y"),
				create("dst/y", "new"), syncDir("dst", "src"),
			},
			exist:   map[string]string{"dst/y": "new"},
			missing: []string{"src/x"},
		},
		{
			name: "unsynced remove of a replaced file",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("src"), mkdir("dst"), syncDir("."),
				create("dst/y", "old"), syncDir("dst"),
				remove("dst/y"), create("src/x", "new"), rename("src/x", "dst/y"),
				syncDir("src"),
			},
			tape:    []byte{1}, // apply the removal of the old dst/y
			exist:   map[string]string{"dst/y": "new"},
			missing: []string{"src/x"},
		},
		{
			name: "directory removal synced before its files",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("d"), create("d/f", "ok"), syncDir(".", "d"),
				remove("d/f"), remove("d"), syncDir("."),
			},
			tape:    []byte{1}, // apply the removal of d/f
			missing: []string{"d", "d/f"},
		},
		{
			name: "directory removal waits for its files",
			steps: []func(*testing.T, *crashfs.FS){
				mkdir("d"), create("d/f", "ok"), syncDir(".", "d"),
				remove("d/f"), remove("d"), syncDir("."),
			},
			exist: map[string]string{"d": "", "d/f": "ok"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfs := crashfs.New()
			for _, step := range tt.steps {
				step(t, cfs)
			}
			m := fuzztape.Machine[*crashfs.FS]{
				Init:   func(*fuzztape.T) *crashfs.FS { return cfs },
				Ops:    []fuzztape.Op[*crashfs.FS]{crashOp()},
				MaxOps: 1,
			}
			tape := append([]byte{0}, tt.tape...)
			tape = append(tape, make([]byte, 16)...)
			if f := m.Exec(tape).Failure; f != nil {
				t.Fatal(f)
			}
			for name, body := range tt.exist {
				fi, err := cfs.Stat(name)
				if err != nil {
					t.Errorf("Stat(%q) after crash: %v", name, err)
					continue
				}
				if fi.IsDir() {
					continue
				}
				if got, err := fs.ReadFile(cfs, name); err != nil || string(got) != body {
					t.Errorf("ReadFile(%q) after crash = %q, %v; want %q", name, got, err, body)
				}
			}
			for _, name := range tt.missing {
				if _, err := cfs.Stat(name); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Stat(%q) after crash = %v, want ErrNotExist", name, err)
				}
			}
		})
	}
}
