// Package watcher turns native file-system events into "this path settled" notifications:
// events are debounced per path for 500 ms, and a file is reported only after its size and
// modification time stayed the same for 1 s, so half-written files are not uploaded.
package watcher

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/syncthing/notify"
)

// Spec timings.
const (
	Debounce  = 500 * time.Millisecond
	Stability = time.Second
	tick      = 250 * time.Millisecond
)

// State is what Stat reports about a path.
type State struct {
	Exists bool
	IsDir  bool
	Size   int64
	Mtime  time.Time
}

type stable struct {
	size  int64
	mtime time.Time
	since time.Time
}

// Debouncer holds paths that changed recently. It is driven by explicit times, so it is
// deterministic under a fake clock. Not safe for concurrent use.
type Debouncer struct {
	last   map[string]time.Time
	stable map[string]stable
}

// NewDebouncer returns an empty Debouncer.
func NewDebouncer() *Debouncer {
	return &Debouncer{last: map[string]time.Time{}, stable: map[string]stable{}}
}

// Touch records an event for path at now.
func (d *Debouncer) Touch(path string, now time.Time) {
	d.last[path] = now
	delete(d.stable, path)
}

// Pending is how many paths are waiting.
func (d *Debouncer) Pending() int { return len(d.last) }

// Due returns the paths that have settled by now: quiet for Debounce, and (for files) unchanged in
// size and mtime for Stability. Deleted paths and folders settle after the debounce alone.
func (d *Debouncer) Due(now time.Time, stat func(path string) State) []string {
	var out []string
	for p, at := range d.last {
		if now.Sub(at) < Debounce {
			continue
		}
		st := stat(p)
		if !st.Exists || st.IsDir {
			out = append(out, p)
			continue
		}
		s, ok := d.stable[p]
		switch {
		case ok && s.size == st.Size && s.mtime.Equal(st.Mtime):
			if now.Sub(s.since) >= Stability {
				out = append(out, p)
			}
		default:
			d.stable[p] = stable{size: st.Size, mtime: st.Mtime, since: now}
		}
	}
	for _, p := range out {
		delete(d.last, p)
		delete(d.stable, p)
	}
	return out
}

// Clock is the time source (the engine's Clock satisfies it).
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// Run watches root recursively until ctx ends, calling settled with each settled path (relative,
// "/"-separated). It returns an error only if the native watch cannot start.
func Run(ctx context.Context, root string, clock Clock, stat func(rel string) State, settled func(rel string)) error {
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	ch := make(chan notify.EventInfo, 4096)
	if err := notify.Watch(filepath.Join(abs, "..."), ch, notify.All); err != nil {
		return err
	}
	defer notify.Stop(ch)
	d := NewDebouncer()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-ch:
			if rel, ok := relPath(abs, ev.Path()); ok {
				d.Touch(rel, clock.Now())
			}
		case <-clock.After(tick):
			for _, p := range d.Due(clock.Now(), stat) {
				settled(p)
			}
		}
	}
}

func relPath(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
