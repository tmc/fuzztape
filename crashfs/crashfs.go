// Package crashfs models a writable file system with tape-driven power cuts.
package crashfs

import (
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tmc/fuzztape"
)

// An FS is a deterministic, in-memory, concurrency-safe writable
// filesystem with tape-driven power-cut semantics.
//
// Writes, truncates, directory creations, renames, and removals update
// the live view immediately and are recorded in a pending log until made
// durable by [File.Sync] (for file data) or [FS.SyncDir] (for
// directory entries). Calling [FS.Crash] simulates a power cut by
// drawing from the [fuzztape.Tape] whether each pending operation is
// dropped, applied completely, or (for writes) torn to a partial prefix.
// Unsynced overwrites and directory operations may survive out of order,
// but a file's size changes (appends and truncates) survive as a prefix,
// as on ext4 (data=ordered), XFS and btrfs: never an append without the
// ones before it.
//
// FS implements [fs.FS], [fs.ReadDirFS], and [fs.StatFS]. All path
// arguments follow [io/fs] rules: slash-separated, relative to the root
// ".", with no leading or trailing slash. The zero value is a ready-to-use
// empty filesystem.
type FS struct {
	mu          sync.Mutex
	initialized bool
	nextIno     uint64
	epoch       uint64

	durable fsState
	live    fsState
	pending []pendingOp

	spaceLimit int64
	nextErr    map[string]error
}

type fsState struct {
	dirs   map[string]fs.FileMode
	files  map[string]uint64
	inodes map[uint64]*inode
}

type inode struct {
	mode fs.FileMode
	data []byte
}

type pendingKind uint8

const (
	pendingWrite pendingKind = iota
	pendingTruncate
	pendingMkdir
	pendingCreate
	pendingRename
	pendingRemove
)

type pendingOp struct {
	kind    pendingKind
	ino     uint64
	off     int64
	size    int64
	data    []byte
	dir     string
	path    string
	oldDir  string
	oldPath string
	newDir  string
	newPath string
	mode    fs.FileMode

	// synced marks a directory operation SyncDir has made durable
	// that still waits for the entry it depends on (its parent
	// directory, or the file it renames or removes) to become
	// durable. It draws nothing at Crash and applies only if that
	// entry is durable by then.
	synced bool
}

// New returns a new empty FS with no faults armed.
func New() *FS {
	c := &FS{}
	c.initLocked()
	return c
}

func (c *FS) initLocked() {
	if c.initialized {
		return
	}
	c.initialized = true
	c.nextIno = 1
	c.durable = newFSState()
	c.live = newFSState()
}

func newFSState() fsState {
	return fsState{
		dirs:   map[string]fs.FileMode{".": fs.ModeDir | 0o755},
		files:  make(map[string]uint64),
		inodes: make(map[uint64]*inode),
	}
}

func cloneFSState(src fsState) fsState {
	dst := fsState{
		dirs:   make(map[string]fs.FileMode, len(src.dirs)),
		files:  make(map[string]uint64, len(src.files)),
		inodes: make(map[uint64]*inode, len(src.inodes)),
	}
	for k, v := range src.dirs {
		dst.dirs[k] = v
	}
	for k, v := range src.files {
		dst.files[k] = v
	}
	for id, in := range src.inodes {
		dst.inodes[id] = &inode{
			mode: in.mode,
			data: slices.Clone(in.data),
		}
	}
	return dst
}

// Reset disarms every fault armed via [FS.FailNext] and clears any
// space limit set via [FS.SetSpaceLimit]. It does not modify files
// or pending writes.
func (c *FS) Reset() {
	c.mu.Lock()
	c.nextErr = nil
	c.spaceLimit = 0
	c.mu.Unlock()
}

// SetSpaceLimit sets the maximum total live file bytes permitted on c.
// Writes that would exceed bytes perform a POSIX-style short write of the
// fitting prefix (if any) and return (n, [syscall.ENOSPC]); truncations that
// would exceed bytes fail with [syscall.ENOSPC]. A limit <= 0 disables the
// space limit.
func (c *FS) SetSpaceLimit(bytes int64) {
	c.mu.Lock()
	c.spaceLimit = bytes
	c.mu.Unlock()
}

// FailNext arms err to be returned by the next operation matching op.
// Recognized op names are "open", "read", "write", "sync", "truncate",
// "rename", "remove", "mkdir", "syncdir", "stat", "readdir", or "" to
// match the next operation of any kind. Passing a nil err disarms op.
func (c *FS) FailNext(op string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		delete(c.nextErr, op)
		return
	}
	if c.nextErr == nil {
		c.nextErr = make(map[string]error)
	}
	c.nextErr[op] = err
}

func (c *FS) takeFaultLocked(op, name string) error {
	if len(c.nextErr) == 0 {
		return nil
	}
	if err, ok := c.nextErr[op]; ok {
		delete(c.nextErr, op)
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	if err, ok := c.nextErr[""]; ok {
		delete(c.nextErr, "")
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	return nil
}

func (c *FS) liveBytesLocked() int64 {
	var total int64
	for _, in := range c.live.inodes {
		total += int64(len(in.data))
	}
	return total
}

func (c *FS) checkSpaceLocked(delta int64, op, name string) error {
	if c.spaceLimit <= 0 || delta <= 0 {
		return nil
	}
	if c.liveBytesLocked()+delta > c.spaceLimit {
		return &fs.PathError{Op: op, Path: name, Err: syscall.ENOSPC}
	}
	return nil
}

func (c *FS) writeLimitLocked(in *inode, off int64, pLen int) (avail int, hitLimit bool) {
	if c.spaceLimit <= 0 || pLen == 0 {
		return pLen, false
	}
	curLen := int64(len(in.data))
	delta := (off + int64(pLen)) - curLen
	if delta <= 0 {
		return pLen, false
	}
	rem := c.spaceLimit - c.liveBytesLocked()
	if delta <= rem {
		return pLen, false
	}
	maxEnd := curLen
	if rem > 0 {
		maxEnd += rem
	}
	fit := maxEnd - off
	if fit <= 0 {
		return 0, true
	}
	if fit > int64(pLen) {
		return pLen, false
	}
	return int(fit), true
}

// Open implements [fs.FS]. It opens the named file or directory for reading.
func (c *FS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("open", name); err != nil {
		return nil, err
	}
	if mode, ok := c.live.dirs[name]; ok {
		return &crashDirFile{
			fs:    c,
			name:  name,
			mode:  mode,
			epoch: c.epoch,
		}, nil
	}
	ino, ok := c.live.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &File{
		fs:    c,
		name:  name,
		ino:   ino,
		flag:  os.O_RDONLY,
		epoch: c.epoch,
	}, nil
}

// OpenFile opens or creates a regular file on c using standard [os] flags
// (O_RDONLY, O_WRONLY, O_RDWR, O_CREATE, O_EXCL, O_TRUNC, O_APPEND).
func (c *FS) OpenFile(name string, flag int, perm fs.FileMode) (*File, error) {
	if !fs.ValidPath(name) || name == "." {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("open", name); err != nil {
		return nil, err
	}
	if _, isDir := c.live.dirs[name]; isDir {
		return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EISDIR}
	}

	ino, exists := c.live.files[name]
	if exists {
		if flag&(os.O_CREATE|os.O_EXCL) == (os.O_CREATE | os.O_EXCL) {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrExist}
		}
		if flag&os.O_TRUNC != 0 && canWrite(flag) {
			c.live.inodes[ino].data = c.live.inodes[ino].data[:0]
			c.pending = append(c.pending, pendingOp{
				kind: pendingTruncate,
				ino:  ino,
				size: 0,
			})
		}
	} else {
		if flag&os.O_CREATE == 0 {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		parent := path.Dir(name)
		if _, ok := c.live.dirs[parent]; !ok {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		mode := perm.Perm()
		if mode == 0 {
			mode = 0o644
		}
		ino = c.nextIno
		c.nextIno++
		c.live.inodes[ino] = &inode{mode: mode}
		c.live.files[name] = ino
		c.pending = append(c.pending, pendingOp{
			kind: pendingCreate,
			dir:  parent,
			path: name,
			ino:  ino,
			mode: mode,
		})
	}

	return &File{
		fs:    c,
		name:  name,
		ino:   ino,
		flag:  flag,
		epoch: c.epoch,
	}, nil
}

// Stat implements [fs.StatFS].
func (c *FS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("stat", name); err != nil {
		return nil, err
	}
	return c.statLocked(name)
}

func (c *FS) statLocked(name string) (fs.FileInfo, error) {
	if mode, ok := c.live.dirs[name]; ok {
		return crashFileInfo{
			name: path.Base(name),
			mode: mode | fs.ModeDir,
		}, nil
	}
	ino, ok := c.live.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	in := c.live.inodes[ino]
	return crashFileInfo{
		name: path.Base(name),
		size: int64(len(in.data)),
		mode: in.mode,
	}, nil
}

// ReadDir implements [fs.ReadDirFS].
func (c *FS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("readdir", name); err != nil {
		return nil, err
	}
	return c.readDirLocked(name)
}

func (c *FS) readDirLocked(name string) ([]fs.DirEntry, error) {
	if _, ok := c.live.dirs[name]; !ok {
		if _, isFile := c.live.files[name]; isFile {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: syscall.ENOTDIR}
		}
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}

	var entries []fs.DirEntry
	for d, mode := range c.live.dirs {
		if d == "." || path.Dir(d) != name {
			continue
		}
		entries = append(entries, crashDirEntry{
			info: crashFileInfo{name: path.Base(d), mode: mode | fs.ModeDir},
		})
	}
	for f, ino := range c.live.files {
		if path.Dir(f) != name {
			continue
		}
		in := c.live.inodes[ino]
		entries = append(entries, crashDirEntry{
			info: crashFileInfo{name: path.Base(f), size: int64(len(in.data)), mode: in.mode},
		})
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	return entries, nil
}

// MkdirAll creates a directory named name, along with any necessary parents.
// New directories are pending until their parent directory is synced via
// [FS.SyncDir].
func (c *FS) MkdirAll(name string, perm fs.FileMode) error {
	if !fs.ValidPath(name) {
		return &fs.PathError{Op: "mkdir", Path: name, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("mkdir", name); err != nil {
		return err
	}
	if name == "." {
		return nil
	}
	mode := perm.Perm()
	if mode == 0 {
		mode = 0o755
	}
	mode |= fs.ModeDir

	parts := strings.Split(name, "/")
	cur := ""
	for _, p := range parts {
		parent := "."
		if cur == "" {
			cur = p
		} else {
			parent = cur
			cur = cur + "/" + p
		}
		if _, isFile := c.live.files[cur]; isFile {
			return &fs.PathError{Op: "mkdir", Path: cur, Err: syscall.ENOTDIR}
		}
		if _, exists := c.live.dirs[cur]; exists {
			continue
		}
		c.live.dirs[cur] = mode
		c.pending = append(c.pending, pendingOp{
			kind: pendingMkdir,
			dir:  parent,
			path: cur,
			mode: mode,
		})
	}
	return nil
}

// Rename atomically renames oldpath to newpath in the live view. If newpath
// already exists as a regular file, it is replaced. The rename is pending
// until [FS.SyncDir] is called on either directory. As on a journaling
// file system, a durable rename makes the file durable at newpath, even
// if the entry that created it at oldpath was never synced.
func (c *FS) Rename(oldpath, newpath string) error {
	if !fs.ValidPath(oldpath) || oldpath == "." {
		return &fs.PathError{Op: "rename", Path: oldpath, Err: fs.ErrInvalid}
	}
	if !fs.ValidPath(newpath) || newpath == "." {
		return &fs.PathError{Op: "rename", Path: newpath, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("rename", oldpath); err != nil {
		return err
	}
	if _, isDir := c.live.dirs[oldpath]; isDir {
		return &fs.PathError{Op: "rename", Path: oldpath, Err: syscall.EISDIR}
	}
	ino, ok := c.live.files[oldpath]
	if !ok {
		return &fs.PathError{Op: "rename", Path: oldpath, Err: fs.ErrNotExist}
	}
	if _, isDir := c.live.dirs[newpath]; isDir {
		return &fs.PathError{Op: "rename", Path: newpath, Err: syscall.EISDIR}
	}
	newDir := path.Dir(newpath)
	if _, ok := c.live.dirs[newDir]; !ok {
		return &fs.PathError{Op: "rename", Path: newpath, Err: fs.ErrNotExist}
	}
	if oldpath == newpath {
		return nil
	}

	delete(c.live.files, oldpath)
	c.live.files[newpath] = ino
	c.pending = append(c.pending, pendingOp{
		kind:    pendingRename,
		oldDir:  path.Dir(oldpath),
		oldPath: oldpath,
		newDir:  newDir,
		newPath: newpath,
		ino:     ino,
		mode:    c.live.inodes[ino].mode,
	})
	return nil
}

// Remove deletes the named file or empty directory from the live view.
// The removal is pending until [FS.SyncDir] is called on the parent
// directory.
func (c *FS) Remove(name string) error {
	if !fs.ValidPath(name) || name == "." {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("remove", name); err != nil {
		return err
	}
	if ino, ok := c.live.files[name]; ok {
		delete(c.live.files, name)
		c.pending = append(c.pending, pendingOp{
			kind: pendingRemove,
			dir:  path.Dir(name),
			path: name,
			ino:  ino,
		})
		return nil
	}
	if _, ok := c.live.dirs[name]; ok {
		if !c.dirEmptyLocked(c.live, name) {
			return &fs.PathError{Op: "remove", Path: name, Err: syscall.ENOTEMPTY}
		}
		delete(c.live.dirs, name)
		c.pending = append(c.pending, pendingOp{
			kind: pendingRemove,
			dir:  path.Dir(name),
			path: name,
		})
		return nil
	}
	return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
}

func (c *FS) dirEmptyLocked(st fsState, dir string) bool {
	for d := range st.dirs {
		if d != "." && path.Dir(d) == dir {
			return false
		}
	}
	for f := range st.files {
		if path.Dir(f) == dir {
			return false
		}
	}
	return true
}

// SyncDir flushes all pending directory entries (creations, renames,
// removals, and subdirectory creations) belonging to dir to durable state.
// It does not flush the entry for dir itself, which belongs to its parent.
// File data is flushed separately via [File.Sync].
//
// An entry SyncDir flushes depends on the entries of the directories
// above it, and a removal also on the entry it removes. Until those are
// durable too, the flushed entry survives a [FS.Crash] only if they do.
// Syncing dir never makes those entries durable. A rename is the one
// exception: it commits the file with it, as on a journaling file
// system, so the file survives at its new name even if the entries that
// created it, or renamed it earlier, were never synced.
func (c *FS) SyncDir(dir string) error {
	if !fs.ValidPath(dir) {
		return &fs.PathError{Op: "syncdir", Path: dir, Err: fs.ErrInvalid}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	if err := c.takeFaultLocked("syncdir", dir); err != nil {
		return err
	}
	if _, ok := c.live.dirs[dir]; !ok {
		if _, isFile := c.live.files[dir]; isFile {
			return &fs.PathError{Op: "syncdir", Path: dir, Err: syscall.ENOTDIR}
		}
		return &fs.PathError{Op: "syncdir", Path: dir, Err: fs.ErrNotExist}
	}

	for i := range c.pending {
		op := &c.pending[i]
		switch op.kind {
		case pendingMkdir, pendingCreate, pendingRemove:
			op.synced = op.synced || op.dir == dir
		case pendingRename:
			op.synced = op.synced || op.oldDir == dir || op.newDir == dir
		}
	}

	// Apply the synced operations whose dependencies are durable, in
	// the order they were issued. Dependencies are issued before the
	// operations that need them, so one pass suffices. An operation
	// that waits keeps the later ones on the same path waiting too, so
	// none overtakes it.
	var waiting map[string]bool
	remaining := c.pending[:0]
	for _, op := range c.pending {
		if op.synced {
			paths := op.paths()
			if !slices.ContainsFunc(paths, func(p string) bool { return waiting[p] }) && applyDirOp(&c.durable, op) {
				if op.kind == pendingRename {
					// The file is durable under its new name; the
					// earlier operations that named it are done.
					remaining = slices.DeleteFunc(remaining, func(o pendingOp) bool {
						return (o.kind == pendingCreate || o.kind == pendingRename) && o.ino == op.ino
					})
				}
				continue
			}
			if waiting == nil {
				waiting = make(map[string]bool)
			}
			for _, p := range paths {
				waiting[p] = true
			}
		}
		remaining = append(remaining, op)
	}
	c.pending = remaining
	return nil
}

// paths returns the paths of the entries a directory operation changes.
func (op *pendingOp) paths() []string {
	if op.kind == pendingRename {
		return []string{op.oldPath, op.newPath}
	}
	return []string{op.path}
}

// Crash simulates a power cut using choices drawn from t.Tape.
//
// For each pending unsynced write, Crash draws whether the write is
// dropped, applied in full, or torn to a tape-chosen prefix (1 to len-1
// bytes). For each pending truncate or directory operation, Crash draws
// whether it is dropped or applied.
//
// The draws follow the order in which the operations were issued. A
// write draws t.IntN(3): 0 drops it, 1 applies it in full, and 2 tears
// it, keeping the first 1+t.IntN(len-1) bytes; a torn one-byte write
// is dropped. Once a truncate, or a write that extended its file when
// issued, is dropped or torn, the file's later truncates and extending
// writes are dropped and draw nothing. Later overwrites still draw as
// usual, but only bytes below the surviving file size can persist.
// A truncate or directory operation draws t.IntN(2): 0 drops it and
// 1 applies it. An operation that Sync or SyncDir already made durable
// draws nothing; one SyncDir flushed before the entries it depends on
// were durable survives if they do.
//
// Remaining unsynced state is discarded, all open [File] handles
// are invalidated (subsequent calls return [fs.ErrClosed]), and the
// live view is reset to the resulting durable state.
//
// Crash panics if t is nil.
func (c *FS) Crash(t *fuzztape.T) {
	if t == nil {
		panic("crashfs: FS.Crash: nil *fuzztape.T")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()

	// A file's size changes (writes that extend it as issued, and
	// truncates) survive as a prefix; cut marks the files where one
	// was lost.
	size := map[uint64]int64{}
	for _, op := range c.pending {
		if in := c.durable.inodes[op.ino]; in != nil {
			size[op.ino] = int64(len(in.data))
		}
	}
	cut := map[uint64]bool{}
	for _, op := range c.pending {
		switch op.kind {
		case pendingWrite:
			end := op.off + int64(len(op.data))
			grows := end > size[op.ino]
			if grows {
				size[op.ino] = end
				if cut[op.ino] {
					continue
				}
			}
			data := op.data
			switch t.IntN(3) {
			case 0:
				cut[op.ino] = cut[op.ino] || grows
				continue
			case 2:
				cut[op.ino] = cut[op.ino] || grows
				if len(data) == 1 {
					continue
				}
				data = data[:1+t.IntN(len(data)-1)]
			}
			// An overwrite can land beyond EOF if an earlier extension
			// was lost. Draw the tear against the original write first.
			if !grows && cut[op.ino] {
				in := c.durable.inodes[op.ino]
				if in == nil || op.off >= int64(len(in.data)) {
					continue
				}
				data = data[:min(len(data), len(in.data)-int(op.off))]
			}
			applyWrite(&c.durable, op.ino, op.off, data, op.mode)
		case pendingTruncate:
			size[op.ino] = op.size
			if cut[op.ino] {
				continue
			}
			if t.IntN(2) == 1 {
				applyTruncate(&c.durable, op.ino, op.size, op.mode)
			} else {
				cut[op.ino] = true
			}
		case pendingMkdir, pendingCreate, pendingRename, pendingRemove:
			if op.synced || t.IntN(2) == 1 {
				applyDirOp(&c.durable, op)
			}
		}
	}

	gcInodes(&c.durable)
	c.pending = nil
	c.epoch++
	c.live = cloneFSState(c.durable)
}

func applyWrite(st *fsState, ino uint64, off int64, data []byte, mode fs.FileMode) {
	in := st.inodes[ino]
	if in == nil {
		if mode == 0 {
			mode = 0o644
		}
		in = &inode{mode: mode}
		st.inodes[ino] = in
	}
	end := off + int64(len(data))
	if end > int64(len(in.data)) {
		grown := make([]byte, end)
		copy(grown, in.data)
		in.data = grown
	}
	copy(in.data[off:], data)
}

func applyTruncate(st *fsState, ino uint64, size int64, mode fs.FileMode) {
	in := st.inodes[ino]
	if in == nil {
		if mode == 0 {
			mode = 0o644
		}
		in = &inode{mode: mode}
		st.inodes[ino] = in
	}
	if size < int64(len(in.data)) {
		in.data = slices.Clone(in.data[:size])
	} else if size > int64(len(in.data)) {
		grown := make([]byte, size)
		copy(grown, in.data)
		in.data = grown
	}
}

// applyDirOp applies op to st and reports whether it could: whether
// the entries it depends on are in st.
func applyDirOp(st *fsState, op pendingOp) bool {
	switch op.kind {
	case pendingMkdir:
		if _, ok := st.dirs[op.dir]; ok {
			st.dirs[op.path] = op.mode
			return true
		}
	case pendingCreate:
		if _, ok := st.dirs[op.dir]; ok {
			if st.inodes[op.ino] == nil {
				st.inodes[op.ino] = &inode{mode: op.mode}
			}
			st.files[op.path] = op.ino
			return true
		}
	case pendingRename:
		// The file ends up durable at newPath alone, whether or not
		// the entries that named it before were durable.
		if _, ok := st.dirs[op.newDir]; !ok {
			return false
		}
		for p, ino := range st.files {
			if ino == op.ino {
				delete(st.files, p)
			}
		}
		if st.inodes[op.ino] == nil {
			st.inodes[op.ino] = &inode{mode: op.mode}
		}
		st.files[op.newPath] = op.ino
		return true
	case pendingRemove:
		// A file removal removes the file it removed in the live view,
		// not one a later rename put in its place.
		if ino, ok := st.files[op.path]; ok && ino == op.ino {
			delete(st.files, op.path)
			return true
		}
		if _, ok := st.dirs[op.path]; ok {
			// Only remove if empty in durable state.
			empty := true
			for d := range st.dirs {
				if d != "." && path.Dir(d) == op.path {
					empty = false
					break
				}
			}
			if empty {
				for f := range st.files {
					if path.Dir(f) == op.path {
						empty = false
						break
					}
				}
			}
			if empty {
				delete(st.dirs, op.path)
				return true
			}
		}
	}
	return false
}

func gcInodes(st *fsState) {
	used := make(map[uint64]struct{}, len(st.files))
	for _, ino := range st.files {
		used[ino] = struct{}{}
	}
	for id := range st.inodes {
		if _, ok := used[id]; !ok {
			delete(st.inodes, id)
		}
	}
}

// A File is an open regular file handle on a [FS].
// It implements [io.ReadWriteSeeker], [io.ReaderAt], [io.WriterAt],
// [io.Closer], and [fs.File].
type File struct {
	fs     *FS
	name   string
	ino    uint64
	flag   int
	epoch  uint64
	offset int64
	closed bool
}

func canRead(flag int) bool {
	acc := flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR)
	return acc == os.O_RDONLY || acc == os.O_RDWR
}

func canWrite(flag int) bool {
	acc := flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR)
	return acc == os.O_WRONLY || acc == os.O_RDWR
}

func (f *File) checkOpenLocked(op string) (*inode, error) {
	if f.closed || f.epoch != f.fs.epoch {
		return nil, &fs.PathError{Op: op, Path: f.name, Err: fs.ErrClosed}
	}
	in := f.fs.live.inodes[f.ino]
	if in == nil {
		return nil, &fs.PathError{Op: op, Path: f.name, Err: fs.ErrClosed}
	}
	return in, nil
}

// Read implements [io.Reader].
func (f *File) Read(p []byte) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("read")
	if err != nil {
		return 0, err
	}
	if !canRead(f.flag) {
		return 0, &fs.PathError{Op: "read", Path: f.name, Err: fs.ErrPermission}
	}
	if err := f.fs.takeFaultLocked("read", f.name); err != nil {
		return 0, err
	}
	if f.offset >= int64(len(in.data)) {
		return 0, io.EOF
	}
	n := copy(p, in.data[f.offset:])
	f.offset += int64(n)
	return n, nil
}

// ReadAt implements [io.ReaderAt].
func (f *File) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, &fs.PathError{Op: "read", Path: f.name, Err: fs.ErrInvalid}
	}
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("read")
	if err != nil {
		return 0, err
	}
	if !canRead(f.flag) {
		return 0, &fs.PathError{Op: "read", Path: f.name, Err: fs.ErrPermission}
	}
	if err := f.fs.takeFaultLocked("read", f.name); err != nil {
		return 0, err
	}
	if off >= int64(len(in.data)) {
		if len(p) == 0 {
			return 0, nil
		}
		return 0, io.EOF
	}
	n := copy(p, in.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// Write implements [io.Writer]. Writes update the live view immediately and
// remain pending until [File.Sync].
func (f *File) Write(p []byte) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("write")
	if err != nil {
		return 0, err
	}
	if !canWrite(f.flag) {
		return 0, &fs.PathError{Op: "write", Path: f.name, Err: fs.ErrPermission}
	}
	if err := f.fs.takeFaultLocked("write", f.name); err != nil {
		return 0, err
	}
	off := f.offset
	if f.flag&os.O_APPEND != 0 {
		off = int64(len(in.data))
	}
	n, err := f.writeLocked(in, p, off)
	if n > 0 || err == nil {
		f.offset = off + int64(n)
	}
	return n, err
}

// WriteAt implements [io.WriterAt]. Writes update the live view immediately
// and remain pending until [File.Sync].
func (f *File) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, &fs.PathError{Op: "write", Path: f.name, Err: fs.ErrInvalid}
	}
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("write")
	if err != nil {
		return 0, err
	}
	if !canWrite(f.flag) {
		return 0, &fs.PathError{Op: "write", Path: f.name, Err: fs.ErrPermission}
	}
	if f.flag&os.O_APPEND != 0 {
		return 0, &fs.PathError{Op: "write", Path: f.name, Err: fs.ErrInvalid}
	}
	if err := f.fs.takeFaultLocked("write", f.name); err != nil {
		return 0, err
	}
	return f.writeLocked(in, p, off)
}

// writeLocked writes p at off to the live view and logs it as pending,
// short-writing with ENOSPC past the space limit.
func (f *File) writeLocked(in *inode, p []byte, off int64) (int, error) {
	n, short := f.fs.writeLimitLocked(in, off, len(p))
	if !short || n > 0 {
		applyWrite(&f.fs.live, f.ino, off, p[:n], in.mode)
	}
	if n > 0 {
		f.fs.pending = append(f.fs.pending, pendingOp{kind: pendingWrite, ino: f.ino, off: off, data: slices.Clone(p[:n]), mode: in.mode})
	}
	if short {
		return n, &fs.PathError{Op: "write", Path: f.name, Err: syscall.ENOSPC}
	}
	return n, nil
}

// Seek implements [io.Seeker].
func (f *File) Seek(offset int64, whence int) (int64, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("seek")
	if err != nil {
		return 0, err
	}
	var base int64
	switch whence {
	case io.SeekStart:
		base = 0
	case io.SeekCurrent:
		base = f.offset
	case io.SeekEnd:
		base = int64(len(in.data))
	default:
		return 0, &fs.PathError{Op: "seek", Path: f.name, Err: fs.ErrInvalid}
	}
	next := base + offset
	if next < 0 {
		return 0, &fs.PathError{Op: "seek", Path: f.name, Err: fs.ErrInvalid}
	}
	f.offset = next
	return next, nil
}

// Truncate changes the size of the file. It does not change the I/O offset.
// The truncation remains pending until [File.Sync].
func (f *File) Truncate(size int64) error {
	if size < 0 {
		return &fs.PathError{Op: "truncate", Path: f.name, Err: fs.ErrInvalid}
	}
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("truncate")
	if err != nil {
		return err
	}
	if !canWrite(f.flag) {
		return &fs.PathError{Op: "truncate", Path: f.name, Err: fs.ErrPermission}
	}
	if err := f.fs.takeFaultLocked("truncate", f.name); err != nil {
		return err
	}
	if delta := size - int64(len(in.data)); delta > 0 {
		if err := f.fs.checkSpaceLocked(delta, "truncate", f.name); err != nil {
			return err
		}
	}
	applyTruncate(&f.fs.live, f.ino, size, in.mode)
	f.fs.pending = append(f.fs.pending, pendingOp{
		kind: pendingTruncate,
		ino:  f.ino,
		size: size,
		mode: in.mode,
	})
	return nil
}

// Sync flushes all pending writes and truncations for this file to durable
// state. Directory entries (such as the file's creation or rename) are
// flushed separately via [FS.SyncDir].
func (f *File) Sync() error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("sync")
	if err != nil {
		return err
	}
	if err := f.fs.takeFaultLocked("sync", f.name); err != nil {
		return err
	}

	remaining := f.fs.pending[:0]
	for _, op := range f.fs.pending {
		if op.ino == f.ino && (op.kind == pendingWrite || op.kind == pendingTruncate) {
			switch op.kind {
			case pendingWrite:
				applyWrite(&f.fs.durable, op.ino, op.off, op.data, in.mode)
			case pendingTruncate:
				applyTruncate(&f.fs.durable, op.ino, op.size, in.mode)
			}
			continue
		}
		remaining = append(remaining, op)
	}
	f.fs.pending = remaining
	return nil
}

// Stat implements [fs.File].
func (f *File) Stat() (fs.FileInfo, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	in, err := f.checkOpenLocked("stat")
	if err != nil {
		return nil, err
	}
	if err := f.fs.takeFaultLocked("stat", f.name); err != nil {
		return nil, err
	}
	return crashFileInfo{
		name: path.Base(f.name),
		size: int64(len(in.data)),
		mode: in.mode,
	}, nil
}

// Close implements [io.Closer].
func (f *File) Close() error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.closed || f.epoch != f.fs.epoch {
		return &fs.PathError{Op: "close", Path: f.name, Err: fs.ErrClosed}
	}
	f.closed = true
	return nil
}

type crashDirFile struct {
	fs      *FS
	name    string
	mode    fs.FileMode
	epoch   uint64
	closed  bool
	entries []fs.DirEntry
	offset  int
	loaded  bool
}

func (d *crashDirFile) Stat() (fs.FileInfo, error) {
	d.fs.mu.Lock()
	defer d.fs.mu.Unlock()
	if d.closed || d.epoch != d.fs.epoch {
		return nil, &fs.PathError{Op: "stat", Path: d.name, Err: fs.ErrClosed}
	}
	return crashFileInfo{
		name: path.Base(d.name),
		mode: d.mode | fs.ModeDir,
	}, nil
}

func (d *crashDirFile) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: syscall.EISDIR}
}

func (d *crashDirFile) Close() error {
	d.fs.mu.Lock()
	defer d.fs.mu.Unlock()
	if d.closed || d.epoch != d.fs.epoch {
		return &fs.PathError{Op: "close", Path: d.name, Err: fs.ErrClosed}
	}
	d.closed = true
	return nil
}

func (d *crashDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	d.fs.mu.Lock()
	defer d.fs.mu.Unlock()
	if d.closed || d.epoch != d.fs.epoch {
		return nil, &fs.PathError{Op: "readdir", Path: d.name, Err: fs.ErrClosed}
	}
	if err := d.fs.takeFaultLocked("readdir", d.name); err != nil {
		return nil, err
	}
	if !d.loaded {
		entries, err := d.fs.readDirLocked(d.name)
		if err != nil {
			return nil, err
		}
		d.entries = entries
		d.loaded = true
	}
	if n <= 0 {
		out := d.entries[d.offset:]
		d.offset = len(d.entries)
		return out, nil
	}
	if d.offset >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.offset+n, len(d.entries))
	out := d.entries[d.offset:end]
	d.offset = end
	return out, nil
}

type crashFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (fi crashFileInfo) Name() string       { return fi.name }
func (fi crashFileInfo) Size() int64        { return fi.size }
func (fi crashFileInfo) Mode() fs.FileMode  { return fi.mode }
func (fi crashFileInfo) ModTime() time.Time { return time.Time{} }
func (fi crashFileInfo) IsDir() bool        { return fi.mode.IsDir() }
func (fi crashFileInfo) Sys() any           { return nil }

type crashDirEntry struct {
	info crashFileInfo
}

func (de crashDirEntry) Name() string               { return de.info.name }
func (de crashDirEntry) IsDir() bool                { return de.info.IsDir() }
func (de crashDirEntry) Type() fs.FileMode          { return de.info.mode.Type() }
func (de crashDirEntry) Info() (fs.FileInfo, error) { return de.info, nil }
