package faults

import (
	"io/fs"
	"sync"

	"github.com/tmc/fuzztape"
)

// An FS wraps an [fs.FS] with armed, one-shot faults for Open, Read,
// short reads, and mid-ReadDir errors. The zero value is not usable;
// use [NewFS].
//
// FS and its operations are experimental and may change or be removed.
type FS struct {
	fsys fs.FS

	mu           sync.Mutex
	openErr      error
	readErr      error
	shortRead    bool
	shortReadN   int
	readDirErr   error
	readDirAfter int
}

// NewFS returns an FS wrapping fsys with no faults armed.
// It panics if fsys is nil.
func NewFS(fsys fs.FS) *FS {
	if fsys == nil {
		panic("faults: NewFS: nil fs.FS")
	}
	return &FS{fsys: fsys}
}

// Reset disarms every armed fault on f.
func (f *FS) Reset() {
	f.mu.Lock()
	f.openErr = nil
	f.readErr = nil
	f.shortRead, f.shortReadN = false, 0
	f.readDirErr, f.readDirAfter = nil, 0
	f.mu.Unlock()
}

// FailOpen arms err to be returned by the next Open call.
func (f *FS) FailOpen(err error) {
	f.mu.Lock()
	f.openErr = err
	f.mu.Unlock()
}

// FailRead arms err to be returned by the next Read call on any file
// opened through f.
func (f *FS) FailRead(err error) {
	f.mu.Lock()
	f.readErr = err
	f.mu.Unlock()
}

// ShortRead arms the next Read call on any file opened through f to
// cap its read buffer to at most n bytes (minimum 1).
func (f *FS) ShortRead(n int) {
	f.mu.Lock()
	f.shortRead, f.shortReadN = true, max(n, 1)
	f.mu.Unlock()
}

// FailReadDir arms err to be returned by the next ReadDir call after
// returning at most after entries. With after <= 0, ReadDir fails
// immediately with no entries.
func (f *FS) FailReadDir(after int, err error) {
	f.mu.Lock()
	f.readDirAfter, f.readDirErr = max(after, 0), err
	f.mu.Unlock()
}

// Open implements [fs.FS].
func (f *FS) Open(name string) (fs.File, error) {
	f.mu.Lock()
	err := f.openErr
	f.openErr = nil
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	file, err := f.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	if rdf, ok := file.(fs.ReadDirFile); ok {
		return &faultReadDirFile{faultFile: faultFile{f: f, file: file}, rdf: rdf}, nil
	}
	return &faultFile{f: f, file: file}, nil
}

// ReadDir implements [fs.ReadDirFS].
func (f *FS) ReadDir(name string) ([]fs.DirEntry, error) {
	f.mu.Lock()
	err := f.readDirErr
	after := f.readDirAfter
	if err != nil {
		f.readDirErr, f.readDirAfter = nil, 0
	}
	f.mu.Unlock()

	if err != nil && after == 0 {
		return nil, err
	}
	entries, rerr := fs.ReadDir(f.fsys, name)
	if rerr != nil {
		return entries, rerr
	}
	if err != nil {
		if after < len(entries) {
			entries = entries[:after]
		}
		return entries, err
	}
	return entries, nil
}

type faultFile struct {
	f    *FS
	file fs.File
}

func (ff *faultFile) Stat() (fs.FileInfo, error) { return ff.file.Stat() }
func (ff *faultFile) Close() error               { return ff.file.Close() }

func (ff *faultFile) Read(p []byte) (int, error) {
	ff.f.mu.Lock()
	if err := ff.f.readErr; err != nil {
		ff.f.readErr = nil
		ff.f.mu.Unlock()
		return 0, err
	}
	if ff.f.shortRead {
		n := ff.f.shortReadN
		ff.f.shortRead, ff.f.shortReadN = false, 0
		ff.f.mu.Unlock()
		if len(p) > n {
			p = p[:n]
		}
		return ff.file.Read(p)
	}
	ff.f.mu.Unlock()
	return ff.file.Read(p)
}

type faultReadDirFile struct {
	faultFile
	rdf fs.ReadDirFile
}

func (ff *faultReadDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	ff.f.mu.Lock()
	err := ff.f.readDirErr
	after := ff.f.readDirAfter
	if err != nil {
		ff.f.readDirErr, ff.f.readDirAfter = nil, 0
	}
	ff.f.mu.Unlock()

	if err != nil && after == 0 {
		return nil, err
	}
	entries, rerr := ff.rdf.ReadDir(n)
	if rerr != nil {
		return entries, rerr
	}
	if err != nil {
		if after < len(entries) {
			entries = entries[:after]
		}
		return entries, err
	}
	return entries, nil
}

// FSOp returns an op that arms the [FS] selected by get with a fault
// drawn from the tape: an Open error, a Read error, a short Read, or a
// mid-ReadDir error. It panics if errs is empty.
func FSOp[S any](name string, get func(S) *FS, errs ...error) fuzztape.Op[S] {
	mustErrs(errs)
	return fuzztape.Op[S]{
		Name: name,
		Apply: func(t *fuzztape.T, s S) {
			fsys := get(s)
			switch t.IntN(4) {
			case 0:
				fsys.FailOpen(fuzztape.Pick(t.Tape, errs))
			case 1:
				fsys.FailRead(fuzztape.Pick(t.Tape, errs))
			case 2:
				fsys.ShortRead(1 + t.IntN(16))
			case 3:
				fsys.FailReadDir(t.IntN(4), fuzztape.Pick(t.Tape, errs))
			}
		},
	}
}
