package syncengine

import (
	"slices"
	"testing"
	"time"
)

// MemFS stands in for a real disk in the engine tests and the simulator, so its renames must behave like one.
func TestMemFSRename(t *testing.T) {
	m := NewMemFS(time.Now)
	for _, d := range []string{"/a", "/a/c", "/a/c/d"} {
		if err := m.MkdirAll(d); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"/a/x", "/a/c/y", "/a/c/d/z"} {
		w, err := m.Create(f)
		if err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
	}
	if err := m.Rename("/a", "/a/c/a"); err == nil {
		t.Fatal("moved a folder into itself")
	}
	if err := m.Rename("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	var got []string
	var walk func(dir string)
	walk = func(dir string) {
		des, _ := m.ReadDir(dir)
		for _, de := range des {
			got = append(got, dir+"/"+de.Name())
			if de.IsDir() {
				walk(dir + "/" + de.Name())
			}
		}
	}
	walk("")
	want := []string{"/b", "/b/c", "/b/c/d", "/b/c/d/z", "/b/c/y", "/b/x"}
	if !slices.Equal(got, want) {
		t.Fatalf("after rename: %v, want %v", got, want)
	}
}
