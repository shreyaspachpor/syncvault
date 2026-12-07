// Package scanner walks the sync folder.
package scanner

import (
	"io/fs"
	"path"
	"path/filepath"
	"time"
)

// FS is the part of the engine's file system the scanner needs.
type FS interface {
	ReadDir(name string) ([]fs.DirEntry, error)
}

// Entry is one file or folder found on disk.
type Entry struct {
	Path  string // relative to the root, "/"-separated
	IsDir bool
	Size  int64
	Mtime time.Time
}

// Walk lists everything under root, parents before children, skipping what ignored reports
// (ignored folders are not descended into). Unreadable folders are reported through onErr and skipped.
func Walk(fsys FS, root string, ignored func(rel string, isDir bool) bool, onErr func(rel string, err error)) []Entry {
	var out []Entry
	var walk func(rel string)
	walk = func(rel string) {
		des, err := fsys.ReadDir(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			onErr(rel, err)
			return
		}
		for _, de := range des {
			p := path.Join(rel, de.Name())
			if ignored(p, de.IsDir()) {
				continue
			}
			info, err := de.Info()
			if err != nil {
				onErr(p, err)
				continue
			}
			if de.IsDir() {
				out = append(out, Entry{Path: p, IsDir: true, Mtime: info.ModTime()})
				walk(p)
				continue
			}
			if !info.Mode().IsRegular() {
				continue // symlinks, devices and sockets are not synced
			}
			out = append(out, Entry{Path: p, Size: info.Size(), Mtime: info.ModTime()})
		}
	}
	walk("")
	return out
}
