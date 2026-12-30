// Package crashfs is files in memory that lose what was not synced when the
// power fails, for tests. It is made after sqlite3's src/test6.c: what is
// written waits in a list until its file is synced, and a power failure
// writes each thing in the list, or not, or in part, or as garbage. The
// creation and deletion of files wait in the same way, for SyncDir.
package crashfs

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"slices"
	"sync"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

const sector = 512

// The kinds of Op.
const (
	Write    = "write"
	Truncate = "truncate"
	Sync     = "sync"
	SyncDir  = "syncdir"
	Create   = "create"
	Remove   = "remove"
)

// Op is an operation that changes the files or makes changes durable.
type Op struct{ Kind, Name string }

// Temp is the name of the temporary files.
const Temp = "(temp)"

// FS is a set of files. Its methods may be called from one goroutine at a
// time but for those of the files.
type FS struct {
	// Before, if set, is called before each Op. An error keeps the
	// operation from being done, and is what it returns.
	Before func(Op) error
	// Ignore, if set, says which syncs to leave out while claiming they
	// were done.
	Ignore func(Op) bool

	mu    sync.Mutex
	files map[string]*inode
	// durable is the directory as last synced, pending the changes since.
	durable map[string]*inode
	pending []entry
}

// entry is a file created, or deleted when node is nil.
type entry struct {
	name string
	node *inode
}

type inode struct {
	data, durable []byte
	pending       []change
}

// change is a write of data at off, or a truncation to off when data is nil.
type change struct {
	off  int64
	data []byte
}

func (c change) apply(b []byte) []byte {
	if c.data == nil {
		return append(b[:min(int64(len(b)), c.off):min(int64(len(b)), c.off)], make([]byte, max(0, c.off-int64(len(b))))...)
	}
	if end := c.off + int64(len(c.data)); end > int64(len(b)) {
		b = append(b, make([]byte, end-int64(len(b)))...)
	}
	copy(b[c.off:], c.data)
	return b
}

// New returns an FS that holds files, all durable.
func New(files map[string][]byte) *FS {
	f := &FS{files: map[string]*inode{}}
	for name, b := range files {
		f.files[name] = &inode{data: bytes.Clone(b), durable: bytes.Clone(b)}
	}
	f.durable = maps.Clone(f.files)
	return f
}

// Files returns what the files hold now, as a program that did not lose
// power sees them.
func (f *FS) Files() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[string][]byte{}
	for name, n := range f.files {
		m[name] = bytes.Clone(n.data)
	}
	return m
}

// Unsynced reports whether the deletion of name can still be lost.
func (f *FS) Unsynced(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.pending, func(e entry) bool { return e.name == name && e.node == nil })
}

// Crash returns what the files may hold after a power failure now. The FS
// goes on as if there was none.
func (f *FS) Crash(rnd *rand.Rand) map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Some failures lose nearly all, some nearly nothing.
	kept := []int{0, 20, 50, 80, 100}[rnd.Intn(5)]
	keep := func() bool { return rnd.Intn(100) < kept }
	dir := maps.Clone(f.durable)
	for _, e := range f.pending {
		if !keep() {
			continue
		}
		if e.node == nil {
			delete(dir, e.name)
		} else {
			dir[e.name] = e.node
		}
	}
	m := map[string][]byte{}
	for _, name := range slices.Sorted(maps.Keys(dir)) {
		b := bytes.Clone(dir[name].durable)
		for _, c := range dir[name].pending {
			switch how := rnd.Intn(4); {
			case c.data == nil || how < 2:
				if keep() {
					b = c.apply(b)
				}
			case how == 2: // some of its sectors
				for at := int64(0); at < int64(len(c.data)); {
					end := min((c.off+at)/sector*sector+sector-c.off, int64(len(c.data)))
					if keep() {
						b = change{c.off + at, c.data[at:end]}.apply(b)
					}
					at = end
				}
			case !keep(): // garbage
				g := make([]byte, len(c.data))
				rnd.Read(g)
				b = change{c.off, g}.apply(b)
			}
		}
		m[name] = b
	}
	return m
}

// do runs the hook, then op under the lock.
func (f *FS) do(o Op, op func()) error {
	if f.Before != nil {
		if err := f.Before(o); err != nil {
			return err
		}
	}
	if f.Ignore != nil && f.Ignore(o) {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	op()
	return nil
}

func (f *FS) lookup(name string) *inode {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[name]
}

func (f *FS) Open(name string, flag int) (vfs.File, error) {
	n := f.lookup(name)
	if n == nil {
		if flag&os.O_CREATE == 0 {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		n = &inode{}
		if err := f.do(Op{Create, name}, func() {
			f.files[name] = n
			f.pending = append(f.pending, entry{name, n})
		}); err != nil {
			return nil, err
		}
	}
	return &file{f, name, n}, nil
}

func (f *FS) CreateJournal(name, _ string) (vfs.File, error) {
	return f.Open(name, os.O_RDWR|os.O_CREATE)
}

// CreateTemp returns a file that is in no directory, and so is lost when the
// power fails. Its operations have the name Temp.
func (f *FS) CreateTemp() (vfs.File, error) {
	n := &inode{}
	if err := f.do(Op{Create, Temp}, func() {}); err != nil {
		return nil, err
	}
	return &file{f, Temp, n}, nil
}

func (f *FS) Remove(name string) error {
	if f.lookup(name) == nil {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
	}
	return f.do(Op{Remove, name}, func() {
		delete(f.files, name)
		f.pending = append(f.pending, entry{name, nil})
	})
}

func (f *FS) Exists(name string) bool {
	n := f.lookup(name)
	return n != nil && len(n.data) > 0
}

func (f *FS) SyncDir(name string) {
	_ = f.do(Op{SyncDir, name}, func() {
		f.durable, f.pending = maps.Clone(f.files), nil
	})
}

type file struct {
	fs   *FS
	name string
	n    *inode
}

func (f *file) ReadAt(b []byte, off int64) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if off < 0 {
		return 0, fmt.Errorf("crashfs: read at %d", off)
	}
	if off >= int64(len(f.n.data)) {
		return 0, io.EOF
	}
	n := copy(b, f.n.data[off:])
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func (f *file) change(kind string, c change) error {
	return f.fs.do(Op{kind, f.name}, func() {
		f.n.data = c.apply(f.n.data)
		f.n.pending = append(f.n.pending, c)
	})
}

func (f *file) WriteAt(b []byte, off int64) (int, error) {
	if err := f.change(Write, change{off, append([]byte{}, b...)}); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (f *file) Truncate(size int64) error { return f.change(Truncate, change{size, nil}) }

func (f *file) Sync() error {
	return f.fs.do(Op{Sync, f.name}, func() {
		f.n.durable, f.n.pending = bytes.Clone(f.n.data), nil
	})
}

func (f *file) Size() (int64, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	return int64(len(f.n.data)), nil
}

func (f *file) Moved(name string) bool { return f.fs.lookup(name) != f.n }

func (f *file) Close() error { return nil }

// There is one program, so no lock is in its way.
func (f *file) Lock(vfs.LockType, int64, int64) error { return nil }

func (f *file) TestLock(int64, int64) (bool, error) { return false, nil }
