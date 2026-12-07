package scanner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type osFS struct{}

func (osFS) ReadDir(n string) ([]os.DirEntry, error) { return os.ReadDir(n) }

func TestWalkSkipsIgnoredAndListsParentsFirst(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"a/b/c.txt", "a/d.txt", "skip/x.txt", "e.tmp"} {
		full := filepath.Join(root, filepath.FromSlash(p))
		_ = os.MkdirAll(filepath.Dir(full), 0o750)
		if err := os.WriteFile(full, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ignored := func(rel string, _ bool) bool { return rel == "skip" || strings.HasSuffix(rel, ".tmp") }
	var got []string
	for _, e := range Walk(osFS{}, root, ignored, func(string, error) { t.Fatal("unexpected error") }) {
		got = append(got, e.Path)
	}
	if want := []string{"a", "a/b", "a/b/c.txt", "a/d.txt"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
