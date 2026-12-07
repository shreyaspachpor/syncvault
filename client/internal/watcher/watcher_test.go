package watcher

import (
	"slices"
	"testing"
	"time"
)

func TestDebouncerWaitsForQuietAndStableSize(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	size := int64(10)
	stat := func(string) State { return State{Exists: true, Size: size, Mtime: t0} }
	d := NewDebouncer()

	d.Touch("a.txt", at(0))
	if got := d.Due(at(400), stat); len(got) != 0 {
		t.Fatalf("due before the debounce: %v", got)
	}
	d.Touch("a.txt", at(400)) // another write restarts the debounce
	if got := d.Due(at(800), stat); len(got) != 0 {
		t.Fatalf("due 400 ms after the last event: %v", got)
	}
	if got := d.Due(at(900), stat); len(got) != 0 { // quiet now; starts the stability window
		t.Fatalf("due without a stability window: %v", got)
	}
	size = 20 // still being written
	if got := d.Due(at(1500), stat); len(got) != 0 {
		t.Fatalf("due while the size changed: %v", got)
	}
	if got := d.Due(at(2400), stat); len(got) != 0 {
		t.Fatalf("due before 1 s of stability: %v", got)
	}
	if got := d.Due(at(2500), stat); !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("got %v, want a.txt after 1 s stable", got)
	}
	if d.Pending() != 0 {
		t.Fatal("settled path still pending")
	}
}

func TestDebouncerReportsDeletesAndFoldersAfterDebounce(t *testing.T) {
	t0 := time.Unix(1000, 0)
	d := NewDebouncer()
	d.Touch("gone.txt", t0)
	d.Touch("dir", t0)
	stat := func(p string) State {
		if p == "dir" {
			return State{Exists: true, IsDir: true}
		}
		return State{}
	}
	got := d.Due(t0.Add(Debounce), stat)
	slices.Sort(got)
	if !slices.Equal(got, []string{"dir", "gone.txt"}) {
		t.Fatalf("got %v", got)
	}
}
