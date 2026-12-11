package crashfs_test

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"github.com/tmc/fuzztape"
	"github.com/tmc/fuzztape/crashfs"
)

func ExampleFS() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("note.txt", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("durable"))
	_ = f.Sync()
	_ = f.Close()
	_ = cfs.SyncDir(".")

	b, _ := fs.ReadFile(cfs, "note.txt")
	fmt.Println(string(b))
	// Output:
	// durable
}

func ExampleNew() {
	cfs := crashfs.New()
	entries, _ := cfs.ReadDir(".")
	fmt.Println(len(entries))
	// Output:
	// 0
}

func ExampleFS_Open() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("hello.txt", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("hi"))
	_ = f.Close()

	rf, _ := cfs.Open("hello.txt")
	defer rf.Close()
	b, _ := io.ReadAll(rf)
	fmt.Println(string(b))
	// Output:
	// hi
}

func ExampleFS_OpenFile() {
	cfs := crashfs.New()
	f, err := cfs.OpenFile("data.bin", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	fmt.Println(err)
	_ = f.Close()

	_, err = cfs.OpenFile("data.bin", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	fmt.Println(errors.Is(err, fs.ErrExist))
	// Output:
	// <nil>
	// true
}

func ExampleFS_Stat() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("a.txt", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("1234"))
	_ = f.Close()

	info, _ := cfs.Stat("a.txt")
	fmt.Println(info.Name(), info.Size())
	// Output:
	// a.txt 4
}

func ExampleFS_ReadDir() {
	cfs := crashfs.New()
	for _, name := range []string{"b.txt", "a.txt"} {
		f, _ := cfs.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o644)
		_ = f.Close()
	}
	entries, _ := cfs.ReadDir(".")
	for _, e := range entries {
		fmt.Println(e.Name())
	}
	// Output:
	// a.txt
	// b.txt
}

func ExampleFS_MkdirAll() {
	cfs := crashfs.New()
	_ = cfs.MkdirAll("a/b", 0o755)
	info, _ := cfs.Stat("a/b")
	fmt.Println(info.IsDir())
	// Output:
	// true
}

func ExampleFS_Rename() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("tmp", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("v2"))
	_ = f.Close()

	_ = cfs.Rename("tmp", "cfg")
	b, _ := fs.ReadFile(cfs, "cfg")
	fmt.Println(string(b))
	// Output:
	// v2
}

func ExampleFS_Remove() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("old.txt", os.O_CREATE|os.O_RDWR, 0o644)
	_ = f.Close()

	_ = cfs.Remove("old.txt")
	_, err := cfs.Stat("old.txt")
	fmt.Println(errors.Is(err, fs.ErrNotExist))
	// Output:
	// true
}

func ExampleFS_SyncDir() {
	m := fuzztape.Machine[*crashfs.FS]{
		// Init builds a fresh filesystem for each input. Syncing the
		// file and its directory makes both durable.
		Init: func(*fuzztape.T) *crashfs.FS {
			cfs := crashfs.New()
			f, _ := cfs.OpenFile("cfg", os.O_CREATE|os.O_RDWR, 0o644)
			_, _ = f.Write([]byte("ok"))
			_ = f.Sync()
			_ = f.Close()
			_ = cfs.SyncDir(".")
			return cfs
		},
		Ops: []fuzztape.Op[*crashfs.FS]{{
			Name: "crash",
			Apply: func(t *fuzztape.T, c *crashfs.FS) {
				c.Crash(t)
				b, _ := fs.ReadFile(c, "cfg")
				fmt.Println(string(b))
			},
		}},
		MaxOps: 1,
	}
	m.Exec([]byte{0})
	// Output:
	// ok
}

func ExampleFS_Crash() {
	m := fuzztape.Machine[*crashfs.FS]{
		// Init builds a fresh filesystem for each input: "base" is
		// durable, and "+tail" is written but not synced.
		Init: func(*fuzztape.T) *crashfs.FS {
			cfs := crashfs.New()
			f, _ := cfs.OpenFile("wal", os.O_CREATE|os.O_RDWR, 0o644)
			_, _ = f.Write([]byte("base"))
			_ = f.Sync()
			_ = cfs.SyncDir(".")
			_, _ = f.Write([]byte("+tail"))
			return cfs
		},
		Ops: []fuzztape.Op[*crashfs.FS]{{
			Name: "power-cut",
			Apply: func(t *fuzztape.T, c *crashfs.FS) {
				c.Crash(t)
				b, _ := fs.ReadFile(c, "wal")
				fmt.Println(string(b))
			},
		}},
		MaxOps: 1,
	}
	// The first byte selects the op, the second the pending write's
	// outcome, and for a torn write the third its length.
	m.Exec([]byte{0, 0})    // dropped
	m.Exec([]byte{0, 1})    // applied in full
	m.Exec([]byte{0, 2, 1}) // torn
	// Output:
	// base
	// base+tail
	// base+t
}

func ExampleFS_SetSpaceLimit() {
	cfs := crashfs.New()
	cfs.SetSpaceLimit(4)
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	n1, err1 := f.Write([]byte("12345"))
	n2, err2 := f.Write([]byte("6"))
	fmt.Println(n1, errors.Is(err1, syscall.ENOSPC))
	fmt.Println(n2, errors.Is(err2, syscall.ENOSPC))
	// Output:
	// 4 true
	// 0 true
}

func ExampleFS_FailNext() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	cfs.FailNext("sync", syscall.EIO)
	fmt.Println(errors.Is(f.Sync(), syscall.EIO))
	fmt.Println(f.Sync())
	// Output:
	// true
	// <nil>
}

func ExampleFS_Reset() {
	cfs := crashfs.New()
	cfs.SetSpaceLimit(1)
	cfs.FailNext("open", syscall.EIO)
	cfs.Reset()

	f, err := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	fmt.Println(err)
	_, err = f.Write([]byte("hello"))
	fmt.Println(err)
	// Output:
	// <nil>
	// <nil>
}

func ExampleFile() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("rec", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("abc"))
	_, _ = f.Seek(0, io.SeekStart)
	b, _ := io.ReadAll(f)
	_ = f.Close()
	fmt.Println(string(b))
	// Output:
	// abc
}

func ExampleFile_Read() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("go"))
	_, _ = f.Seek(0, io.SeekStart)
	buf := make([]byte, 2)
	n, _ := f.Read(buf)
	fmt.Println(n, string(buf))
	// Output:
	// 2 go
}

func ExampleFile_ReadAt() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("abcdef"))
	buf := make([]byte, 3)
	_, _ = f.ReadAt(buf, 2)
	fmt.Println(string(buf))
	// Output:
	// cde
}

func ExampleFile_Write() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	n, err := f.Write([]byte("hello"))
	fmt.Println(n, err)
	// Output:
	// 5 <nil>
}

func ExampleFile_WriteAt() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("aaaa"))
	_, _ = f.WriteAt([]byte("bb"), 1)
	b, _ := fs.ReadFile(cfs, "f")
	fmt.Println(string(b))
	// Output:
	// abba
}

func ExampleFile_Seek() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("012345"))
	pos, _ := f.Seek(-2, io.SeekEnd)
	buf := make([]byte, 2)
	_, _ = f.Read(buf)
	fmt.Println(pos, string(buf))
	// Output:
	// 4 45
}

func ExampleFile_Truncate() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("abcdef"))
	_ = f.Truncate(3)
	b, _ := fs.ReadFile(cfs, "f")
	fmt.Println(string(b))
	// Output:
	// abc
}

func ExampleFile_Sync() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("ok"))
	fmt.Println(f.Sync())
	// Output:
	// <nil>
}

func ExampleFile_Stat() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	_, _ = f.Write([]byte("123"))
	info, _ := f.Stat()
	fmt.Println(info.Name(), info.Size())
	// Output:
	// f 3
}

func ExampleFile_Close() {
	cfs := crashfs.New()
	f, _ := cfs.OpenFile("f", os.O_CREATE|os.O_RDWR, 0o644)
	fmt.Println(f.Close())
	fmt.Println(errors.Is(f.Close(), fs.ErrClosed))
	// Output:
	// <nil>
	// true
}
