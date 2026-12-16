package syncengine

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// File is an open file. *os.File satisfies it.
type File interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.WriterAt
	io.Closer
	Sync() error
}

// FS is the disk as the engine sees it, so the simulator (CP7) can replace it. Paths are OS paths.
type FS interface {
	Stat(name string) (fs.FileInfo, error)
	Open(name string) (File, error)
	// Create creates or truncates name for reading and writing.
	Create(name string) (File, error)
	Rename(oldName, newName string) error
	// Remove removes a file or an empty folder.
	Remove(name string) error
	MkdirAll(name string) error
	ReadDir(name string) ([]fs.DirEntry, error)
	Chtimes(name string, mtime time.Time) error
	// Chmod sets permission bits; on Windows only the owner-write bit counts (the read-only attribute).
	Chmod(name string, mode fs.FileMode) error
}

// OSFS is the real disk.
type OSFS struct{}

// Stat implements FS.
func (OSFS) Stat(n string) (fs.FileInfo, error) { return os.Stat(n) }

// Open implements FS.
func (OSFS) Open(n string) (File, error) { return os.Open(n) } //nolint:gosec // opening user files under the sync root is the point

// Create implements FS.
func (OSFS) Create(n string) (File, error) { return os.Create(n) } //nolint:gosec // as Open

// Rename implements FS.
func (OSFS) Rename(a, b string) error { return os.Rename(a, b) }

// Remove implements FS.
func (OSFS) Remove(n string) error { return os.Remove(n) }

// MkdirAll implements FS.
func (OSFS) MkdirAll(n string) error { return os.MkdirAll(n, 0o750) }

// ReadDir implements FS.
func (OSFS) ReadDir(n string) ([]fs.DirEntry, error) { return os.ReadDir(n) }

// Chtimes implements FS.
func (OSFS) Chtimes(n string, t time.Time) error { return os.Chtimes(n, t, t) }

// Chmod implements FS.
func (OSFS) Chmod(n string, mode fs.FileMode) error { return os.Chmod(n, mode) }

// MemFS is an in-memory FS for tests and the simulator. Its clock sets modification times.
type MemFS struct {
	mu    sync.Mutex
	nodes map[string]*memNode
	now   func() time.Time
}

type memNode struct {
	dir   bool
	data  []byte
	mtime time.Time
	perm  fs.FileMode // files only; 0 means 0o644
}

// NewMemFS returns an empty MemFS whose root "/" exists. now stamps modification times.
func NewMemFS(now func() time.Time) *MemFS {
	return &MemFS{nodes: map[string]*memNode{"/": {dir: true, mtime: now()}}, now: now}
}

func clean(n string) string { return path.Clean("/" + filepath.ToSlash(n)) }

// Stat implements FS.
func (m *MemFS) Stat(n string) (fs.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n = clean(n)
	nd, ok := m.nodes[n]
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: n, Err: fs.ErrNotExist}
	}
	return memInfo{name: path.Base(n), n: nd, size: int64(len(nd.data))}, nil
}

// Open implements FS.
func (m *MemFS) Open(n string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n = clean(n)
	nd, ok := m.nodes[n]
	if !ok || nd.dir {
		return nil, &fs.PathError{Op: "open", Path: n, Err: fs.ErrNotExist}
	}
	return &memFile{fs: m, name: n}, nil
}

// Create implements FS.
func (m *MemFS) Create(n string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n = clean(n)
	if p, ok := m.nodes[path.Dir(n)]; !ok || !p.dir {
		return nil, &fs.PathError{Op: "create", Path: n, Err: fs.ErrNotExist}
	}
	if nd, ok := m.nodes[n]; ok && nd.dir {
		return nil, &fs.PathError{Op: "create", Path: n, Err: fs.ErrExist}
	}
	m.nodes[n] = &memNode{mtime: m.now()}
	return &memFile{fs: m, name: n}, nil
}

// Rename implements FS.
func (m *MemFS) Rename(a, b string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, b = clean(a), clean(b)
	nd, ok := m.nodes[a]
	if !ok {
		return &fs.PathError{Op: "rename", Path: a, Err: fs.ErrNotExist}
	}
	if p, ok := m.nodes[path.Dir(b)]; !ok || !p.dir {
		return &fs.PathError{Op: "rename", Path: b, Err: fs.ErrNotExist}
	}
	if strings.HasPrefix(b, a+"/") { // like a real disk: a folder cannot move into itself
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: errors.New("invalid argument")}
	}
	if old, ok := m.nodes[b]; ok && a != b && (old.dir || nd.dir) { // like a real disk: only a file replaces a file
		return &fs.PathError{Op: "rename", Path: b, Err: fs.ErrExist}
	}
	moved := map[string]*memNode{} // collected first: inserting while ranging over a map is nondeterministic
	for k, v := range m.nodes {
		if k == a || strings.HasPrefix(k, a+"/") {
			moved[b+k[len(a):]] = v
			delete(m.nodes, k)
		}
	}
	maps.Copy(m.nodes, moved)
	return nil
}

// Remove implements FS.
func (m *MemFS) Remove(n string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n = clean(n)
	if _, ok := m.nodes[n]; !ok {
		return &fs.PathError{Op: "remove", Path: n, Err: fs.ErrNotExist}
	}
	for k := range m.nodes {
		if strings.HasPrefix(k, n+"/") {
			return &fs.PathError{Op: "remove", Path: n, Err: errors.New("directory not empty")}
		}
	}
	delete(m.nodes, n)
	return nil
}

// MkdirAll implements FS.
func (m *MemFS) MkdirAll(n string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n = clean(n)
	for p := n; ; p = path.Dir(p) {
		if nd, ok := m.nodes[p]; ok {
			if !nd.dir {
				return &fs.PathError{Op: "mkdir", Path: p, Err: fs.ErrExist}
			}
		} else {
			m.nodes[p] = &memNode{dir: true, mtime: m.now()}
		}
		if p == "/" {
			return nil
		}
	}
}

// ReadDir implements FS.
func (m *MemFS) ReadDir(n string) ([]fs.DirEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n = clean(n)
	if nd, ok := m.nodes[n]; !ok || !nd.dir {
		return nil, &fs.PathError{Op: "readdir", Path: n, Err: fs.ErrNotExist}
	}
	var out []fs.DirEntry
	for k, v := range m.nodes {
		if k != "/" && path.Dir(k) == n {
			out = append(out, fs.FileInfoToDirEntry(memInfo{name: path.Base(k), n: v, size: int64(len(v.data))}))
		}
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

// Chmod implements FS.
func (m *MemFS) Chmod(n string, mode fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	nd, ok := m.nodes[clean(n)]
	if !ok {
		return &fs.PathError{Op: "chmod", Path: n, Err: fs.ErrNotExist}
	}
	nd.perm = mode.Perm()
	return nil
}

// Chtimes implements FS.
func (m *MemFS) Chtimes(n string, t time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	nd, ok := m.nodes[clean(n)]
	if !ok {
		return &fs.PathError{Op: "chtimes", Path: n, Err: fs.ErrNotExist}
	}
	nd.mtime = t
	return nil
}

type memInfo struct {
	name string
	n    *memNode
	size int64
}

func (i memInfo) Name() string       { return i.name }
func (i memInfo) Size() int64        { return i.size }
func (i memInfo) ModTime() time.Time { return i.n.mtime }
func (i memInfo) IsDir() bool        { return i.n.dir }
func (i memInfo) Sys() any           { return nil }
func (i memInfo) Mode() fs.FileMode {
	if i.n.dir {
		return fs.ModeDir | 0o755
	}
	if i.n.perm != 0 {
		return i.n.perm
	}
	return 0o644
}

type memFile struct {
	fs   *MemFS
	name string
	off  int64
}

func (f *memFile) node() (*memNode, error) {
	nd, ok := f.fs.nodes[f.name]
	if !ok {
		return nil, &fs.PathError{Op: "file", Path: f.name, Err: fs.ErrNotExist}
	}
	return nd, nil
}

func (f *memFile) Read(p []byte) (int, error) {
	n, err := f.ReadAt(p, f.off)
	f.off += int64(n)
	if errors.Is(err, io.EOF) && n > 0 {
		err = nil
	}
	return n, err
}

func (f *memFile) ReadAt(p []byte, off int64) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	nd, err := f.node()
	if err != nil {
		return 0, err
	}
	if off >= int64(len(nd.data)) {
		return 0, io.EOF
	}
	n := copy(p, nd.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *memFile) Write(p []byte) (int, error) {
	n, err := f.WriteAt(p, f.off)
	f.off += int64(n)
	return n, err
}

func (f *memFile) WriteAt(p []byte, off int64) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	nd, err := f.node()
	if err != nil {
		return 0, err
	}
	if end := off + int64(len(p)); end > int64(len(nd.data)) {
		nd.data = append(nd.data, make([]byte, end-int64(len(nd.data)))...)
	}
	copy(nd.data[off:], p)
	nd.mtime = f.fs.now()
	return len(p), nil
}

func (f *memFile) Close() error { return nil }
func (f *memFile) Sync() error  { return nil }

// Clock is time as the engine sees it, so the simulator can fake it.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the wall clock.
type RealClock struct{}

// Now implements Clock.
func (RealClock) Now() time.Time { return time.Now() }

// After implements Clock.
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
