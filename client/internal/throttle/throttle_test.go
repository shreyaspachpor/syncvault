package throttle

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

// fakeTime is a clock whose sleeps just advance it.
type fakeTime struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeTime) now() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.t }
func (f *fakeTime) sleep(_ context.Context, d time.Duration) error {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
	return nil
}

func newFake(rate int) (*Limiter, *fakeTime) {
	f := &fakeTime{t: time.Unix(1000, 0)}
	l := &Limiter{now: f.now, sleep: f.sleep}
	l.SetRate(rate)
	return l, f
}

func TestThroughput(t *testing.T) {
	l, f := newFake(100 << 10)
	start := f.now()
	n, err := io.Copy(io.Discard, l.Reader(t.Context(), bytes.NewReader(make([]byte, 1<<20))))
	if err != nil || n != 1<<20 {
		t.Fatalf("copy: %d %v", n, err)
	}
	// 1 MiB at 100 KiB/s, the bucket starting empty: 10.24 s.
	got := f.now().Sub(start).Seconds()
	if got < 10.1 || got > 10.4 {
		t.Fatalf("took %.2fs, want ~10.24s", got)
	}
}

func TestUnlimitedAndChange(t *testing.T) {
	l, f := newFake(0)
	start := f.now()
	_ = l.Wait(t.Context(), 10<<20)
	if f.now() != start {
		t.Fatal("unlimited limiter slept")
	}
	l.SetRate(1 << 20)
	_ = l.Wait(t.Context(), 1<<20) // bucket starts empty: 1 s of debt
	if d := f.now().Sub(start).Seconds(); d < 0.9 || d > 1.05 {
		t.Fatalf("after limit set: slept %.2fs", d)
	}
	l.SetRate(0)
	before := f.now()
	_ = l.Wait(t.Context(), 10<<20)
	if f.now() != before {
		t.Fatal("limit removal did not take effect")
	}
}

func TestSharedAcrossGoroutines(t *testing.T) {
	l, f := newFake(200 << 10)
	start := f.now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _ = l.Wait(t.Context(), 256<<10) })
	}
	wg.Wait()
	// 1 MiB total at 200 KiB/s from an empty bucket: ~5.1 s whichever goroutine paid it.
	if d := f.now().Sub(start).Seconds(); d < 4.6 {
		t.Fatalf("four transfers took %.2fs together, want >= 4.6s", d)
	}
}
