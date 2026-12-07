// Package merkle hashes folder trees so two replicas can find their differences
// by walking only the folders whose hashes differ (spec: "Merkle tree resync").
package merkle

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

// Entry is one child of a folder: Hash is the child folder's hash or the file's content_hash.
type Entry struct {
	Name  string
	IsDir bool
	Hash  hashing.Hash
}

// FolderHash returns the canonical hash of a folder's direct children.
//
// Encoding: entries sorted by Name bytewise (names are NFC and unique per folder, so the
// order is total), each written as uvarint(len(name)) || name || isDir (0 or 1) || 32-byte
// hash, then BLAKE3 of the concatenation. An empty folder hashes the empty input.
// The caller's slice is not modified.
func FolderHash(entries []Entry) hashing.Hash {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
	var buf []byte
	for _, e := range sorted {
		buf = binary.AppendUvarint(buf, uint64(len(e.Name)))
		buf = append(buf, e.Name...)
		if e.IsDir {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
		buf = append(buf, e.Hash[:]...)
	}
	return hashing.Sum(buf)
}

// Node is a local tree. Files carry their content hash; Compute fills folder hashes.
type Node struct {
	Name     string
	IsDir    bool
	Hash     hashing.Hash
	Children []*Node
}

// Compute fills every folder's Hash bottom-up and returns the root's hash.
func Compute(n *Node) hashing.Hash {
	if !n.IsDir {
		return n.Hash
	}
	entries := make([]Entry, len(n.Children))
	for i, c := range n.Children {
		entries[i] = Entry{Name: c.Name, IsDir: c.IsDir, Hash: Compute(c)}
	}
	n.Hash = FolderHash(entries)
	return n.Hash
}

// Lister returns the direct children of the remote folder at path ("" is the root,
// segments joined by "/"), the way GetTreeHash serves them one level at a time.
type Lister interface {
	Children(path string) ([]Entry, error)
}

// Kind says how the remote differs from the local tree at a path.
type Kind int

// Change kinds, from the remote's point of view.
const (
	Added       Kind = iota + 1 // on the remote only
	Removed                     // local only
	Modified                    // a file on both sides with different content
	TypeChanged                 // a file on one side, a folder on the other
)

func (k Kind) String() string {
	return [...]string{"?", "added", "removed", "modified", "type-changed"}[k]
}

// Change is one differing path. Folders present on both sides are never reported as
// Modified; only the files beneath them are.
type Change struct {
	Path string
	Kind Kind
}

// Diff compares local (whose folder hashes it computes) with remote, listing only remote
// folders whose hashes differ from local, plus folders that exist only on the remote.
// It returns the changes sorted by path and how many remote listings it made.
func Diff(local *Node, remote Lister) (changes []Change, visited int, err error) {
	if !local.IsDir {
		return nil, 0, fmt.Errorf("merkle: local root is not a folder")
	}
	Compute(local)
	d := differ{remote: remote}
	if err := d.dir("", local); err != nil {
		return nil, d.visited, err
	}
	slices.SortFunc(d.changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return d.changes, d.visited, nil
}

type differ struct {
	remote  Lister
	changes []Change
	visited int
}

func (d *differ) list(path string) ([]Entry, error) {
	d.visited++
	entries, err := d.remote.Children(path)
	if err != nil {
		return nil, fmt.Errorf("merkle: list %q: %w", path, err)
	}
	return entries, nil
}

// dir compares a local folder with the remote folder at the same path.
func (d *differ) dir(path string, local *Node) error {
	remote, err := d.list(path)
	if err != nil {
		return err
	}
	locals := make(map[string]*Node, len(local.Children))
	for _, c := range local.Children {
		locals[c.Name] = c
	}
	for _, r := range remote {
		p := join(path, r.Name)
		l, ok := locals[r.Name]
		delete(locals, r.Name)
		switch {
		case !ok:
			if err := d.added(p, r); err != nil {
				return err
			}
		case l.IsDir != r.IsDir:
			d.changes = append(d.changes, Change{p, TypeChanged})
			if l.IsDir {
				d.removedUnder(p, l)
			} else if err := d.addedUnder(p); err != nil {
				return err
			}
		case l.Hash == r.Hash:
			// identical subtree or file: nothing to walk
		case l.IsDir:
			if err := d.dir(p, l); err != nil {
				return err
			}
		default:
			d.changes = append(d.changes, Change{p, Modified})
		}
	}
	for name, l := range locals {
		p := join(path, name)
		d.changes = append(d.changes, Change{p, Removed})
		if l.IsDir {
			d.removedUnder(p, l)
		}
	}
	return nil
}

func (d *differ) added(path string, e Entry) error {
	d.changes = append(d.changes, Change{path, Added})
	if e.IsDir {
		return d.addedUnder(path)
	}
	return nil
}

// addedUnder reports every descendant of a remote-only folder as added.
func (d *differ) addedUnder(path string) error {
	entries, err := d.list(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := d.added(join(path, e.Name), e); err != nil {
			return err
		}
	}
	return nil
}

// removedUnder reports every descendant of a local-only folder as removed.
func (d *differ) removedUnder(path string, n *Node) {
	for _, c := range n.Children {
		p := join(path, c.Name)
		d.changes = append(d.changes, Change{p, Removed})
		if c.IsDir {
			d.removedUnder(p, c)
		}
	}
}

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}
