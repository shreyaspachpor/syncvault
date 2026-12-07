package merkle

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

func file(name, content string) *Node {
	return &Node{Name: name, Hash: hashing.Sum([]byte(content))}
}

func dir(name string, children ...*Node) *Node {
	return &Node{Name: name, IsDir: true, Children: children}
}

func sample() *Node {
	return dir("", file("a.txt", "a"), dir("docs", file("b.md", "b")), dir("empty"))
}

// treeLister serves a computed remote tree one level at a time, like GetTreeHash.
type treeLister struct{ root *Node }

func (t treeLister) Children(path string) ([]Entry, error) {
	n := t.root
	if path != "" {
		for _, seg := range strings.Split(path, "/") {
			n = child(n, seg)
			if n == nil || !n.IsDir {
				return nil, fmt.Errorf("no folder %q", path)
			}
		}
	}
	out := make([]Entry, len(n.Children))
	for i, c := range n.Children {
		out[i] = Entry{Name: c.Name, IsDir: c.IsDir, Hash: c.Hash}
	}
	return out, nil
}

func child(n *Node, name string) *Node {
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestKnownAnswer(t *testing.T) {
	// Pinned so the canonical encoding cannot drift silently: clients and servers must agree.
	const want = "379519a35ef126182736ba7ab8991e0ce0f3403786a055e0f2c96f4d4be5619a"
	if got := Compute(sample()).String(); got != want {
		t.Fatalf("root hash = %s, want %s", got, want)
	}
	if got, want := FolderHash(nil), hashing.Sum(nil); got != want {
		t.Fatalf("empty folder = %s, want hash of empty input %s", got, want)
	}
}

func TestFolderHashOrderIndependentAndNonMutating(t *testing.T) {
	es := []Entry{
		{Name: "z", Hash: hashing.Sum([]byte("1"))},
		{Name: "a", IsDir: true, Hash: hashing.Sum([]byte("2"))},
		{Name: "m", Hash: hashing.Sum([]byte("3"))},
	}
	orig := slices.Clone(es)
	h := FolderHash(es)
	if !slices.Equal(es, orig) {
		t.Fatal("FolderHash reordered the caller's slice")
	}
	if FolderHash([]Entry{es[2], es[0], es[1]}) != h {
		t.Fatal("hash depends on input order")
	}
}

func TestRootChangesOnEveryKindOfEdit(t *testing.T) {
	base := Compute(sample())
	edits := map[string]func(*Node){
		"rename":  func(r *Node) { r.Children[0].Name = "c.txt" },
		"content": func(r *Node) { r.Children[1].Children[0].Hash = hashing.Sum([]byte("B")) },
		"is_dir":  func(r *Node) { r.Children[2].IsDir = false },
		"add":     func(r *Node) { r.Children[2].Children = append(r.Children[2].Children, file("n", "")) },
	}
	for name, edit := range edits {
		r := sample()
		edit(r)
		if Compute(r) == base {
			t.Errorf("%s did not change the root hash", name)
		}
	}
}

func TestIdenticalTreesListOnlyRoot(t *testing.T) {
	remote := sample()
	Compute(remote)
	changes, visited, err := Diff(sample(), treeLister{remote})
	if err != nil || len(changes) != 0 || visited != 1 {
		t.Fatalf("changes=%v visited=%d err=%v, want none, 1, nil", changes, visited, err)
	}
}

func TestDiffPropagatesListerErrors(t *testing.T) {
	_, _, err := Diff(sample(), failLister{})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want errBoom", err)
	}
}

var errBoom = errors.New("boom")

type failLister struct{}

func (failLister) Children(string) ([]Entry, error) { return nil, errBoom }

// TestDiffMatchesBruteForce is the CP5 acceptance test: on random trees and edits, the
// level-by-level Diff reports exactly what a full flattened comparison reports, and lists
// only the root plus remote folders whose hashes differ from local.
func TestDiffMatchesBruteForce(t *testing.T) {
	for seed := range uint64(2000) {
		r := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // deterministic, seeded test data
		local := randTree(r, 4)
		remote := clone(local)
		for range 1 + r.IntN(3) {
			mutate(r, remote)
		}
		Compute(remote)
		got, visited, err := Diff(local, treeLister{remote})
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if want := bruteForce(local, remote); !slices.Equal(got, want) {
			t.Fatalf("seed %d:\n got %v\nwant %v", seed, got, want)
		}
		if want := 1 + differingRemoteDirs(local, remote); visited != want {
			t.Fatalf("seed %d: visited %d folders, want %d", seed, visited, want)
		}
	}
}

type info struct {
	dir  bool
	hash hashing.Hash
}

func flatten(n *Node, path string, m map[string]info) map[string]info {
	for _, c := range n.Children {
		p := join(path, c.Name)
		m[p] = info{c.IsDir, c.Hash}
		if c.IsDir {
			flatten(c, p, m)
		}
	}
	return m
}

func bruteForce(local, remote *Node) []Change {
	lm := flatten(local, "", map[string]info{})
	rm := flatten(remote, "", map[string]info{})
	var out []Change
	for p, r := range rm {
		l, ok := lm[p]
		switch {
		case !ok:
			out = append(out, Change{p, Added})
		case l.dir != r.dir:
			out = append(out, Change{p, TypeChanged})
		case !r.dir && l.hash != r.hash:
			out = append(out, Change{p, Modified})
		}
	}
	for p := range lm {
		if _, ok := rm[p]; !ok {
			out = append(out, Change{p, Removed})
		}
	}
	slices.SortFunc(out, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// differingRemoteDirs counts non-root remote folders that local lacks as a folder with the same hash.
func differingRemoteDirs(local, remote *Node) int {
	lm := flatten(local, "", map[string]info{})
	n := 0
	for p, r := range flatten(remote, "", map[string]info{}) {
		if l, ok := lm[p]; r.dir && (!ok || !l.dir || l.hash != r.hash) {
			n++
		}
	}
	return n
}

var (
	names    = []string{"a", "b", "c", "d", "e", "f"}
	contents = []string{"0", "1", "2", "3"} // few contents, so some edits are no-ops
)

func randTree(r *rand.Rand, depth int) *Node {
	n := dir("")
	for range r.IntN(5) {
		name := names[r.IntN(len(names))]
		if child(n, name) != nil {
			continue
		}
		n.Children = append(n.Children, randNode(r, name, depth))
	}
	return n
}

func randNode(r *rand.Rand, name string, depth int) *Node {
	if depth > 0 && r.IntN(3) == 0 {
		c := randTree(r, depth-1)
		c.Name = name
		return c
	}
	return file(name, contents[r.IntN(len(contents))])
}

func clone(n *Node) *Node {
	c := *n
	c.Children = make([]*Node, len(n.Children))
	for i, ch := range n.Children {
		c.Children[i] = clone(ch)
	}
	return &c
}

func dirs(n *Node, out []*Node) []*Node {
	out = append(out, n)
	for _, c := range n.Children {
		if c.IsDir {
			out = dirs(c, out)
		}
	}
	return out
}

// mutate applies one random edit to a random folder: add, delete, rename, edit content or flip type.
func mutate(r *rand.Rand, root *Node) {
	all := dirs(root, nil)
	d := all[r.IntN(len(all))]
	op := r.IntN(5)
	if len(d.Children) == 0 {
		op = 0
	}
	switch op {
	case 0: // add
		name := names[r.IntN(len(names))]
		if child(d, name) == nil {
			d.Children = append(d.Children, randNode(r, name, 2))
		}
	case 1: // delete
		i := r.IntN(len(d.Children))
		d.Children = slices.Delete(d.Children, i, i+1)
	case 2: // rename
		c := d.Children[r.IntN(len(d.Children))]
		if name := names[r.IntN(len(names))]; child(d, name) == nil {
			c.Name = name
		}
	case 3: // edit content of a file child
		c := d.Children[r.IntN(len(d.Children))]
		if !c.IsDir {
			c.Hash = hashing.Sum([]byte(contents[r.IntN(len(contents))]))
		}
	case 4: // flip type
		i := r.IntN(len(d.Children))
		c := d.Children[i]
		if c.IsDir {
			d.Children[i] = file(c.Name, "x")
		} else {
			n := randTree(r, 1)
			n.Name = c.Name
			d.Children[i] = n
		}
	}
}

func BenchmarkCompute100kFiles(b *testing.B) {
	root := dir("")
	for i := range 100 {
		d := dir(fmt.Sprintf("dir%03d", i))
		for j := range 1000 {
			d.Children = append(d.Children, file(fmt.Sprintf("file%04d", j), fmt.Sprint(i, j)))
		}
		root.Children = append(root.Children, d)
	}
	b.ResetTimer()
	for range b.N {
		Compute(root)
	}
}
