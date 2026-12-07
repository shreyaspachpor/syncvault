package logging

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRotatorRotatesAndKeepsBackups(t *testing.T) {
	dir := t.TempDir()
	r := &Rotator{Path: filepath.Join(dir, "x.log"), Max: 100, Keep: 2}
	defer r.Close()
	line := bytes.Repeat([]byte("a"), 40)
	for i := 0; i < 10; i++ { // 400 bytes at 2 lines per file
		if _, err := r.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"x.log", "x.log.1", "x.log.2"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.Size() > 100 {
			t.Errorf("%s is %d bytes, over the limit", name, st.Size())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x.log.3")); !os.IsNotExist(err) {
		t.Errorf("x.log.3 should not exist: %v", err)
	}
}

func TestRotatorAppendsToExistingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(p, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Rotator{Path: p, Max: 1 << 20, Keep: 1}
	if _, err := r.Write([]byte("new\n")); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if b, _ := os.ReadFile(p); //nolint:gosec // test temp file
	string(b) != "old\nnew\n" {
		t.Fatalf("got %q", b)
	}
}
