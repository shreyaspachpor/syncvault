// Package throttle is a small shared token-bucket byte limiter.
package throttle

import (
	"context"
	"io"
	"sync"
	"time"
)

// burst is how many bytes may pass at once before the rate applies.
const burst = 64 << 10

// Limiter limits bytes per second across every goroutine that uses it. The zero value is unlimited.
type Limiter struct {
	mu     sync.Mutex
	rate   float64 // bytes per second; 0 = unlimited
	tokens float64 // may go negative: that is the debt the next callers sleep off
	last   time.Time

	now   func() time.Time // fakes for tests
	sleep func(ctx context.Context, d time.Duration) error
}

func (l *Limiter) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// refill must be called with l.mu held.
func (l *Limiter) refill() {
	now := l.clock()
	if l.rate > 0 && !l.last.IsZero() {
		l.tokens = min(l.tokens+now.Sub(l.last).Seconds()*l.rate, burst)
	}
	l.last = now
}

// SetRate changes the limit; it applies to transfers already running. 0 means unlimited.
func (l *Limiter) SetRate(bytesPerSec int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refill()
	l.rate = float64(max(bytesPerSec, 0))
	l.tokens = min(l.tokens, burst)
}

// Wait blocks until n bytes may pass.
func (l *Limiter) Wait(ctx context.Context, n int) error {
	l.mu.Lock()
	l.refill()
	if l.rate == 0 {
		l.mu.Unlock()
		return nil
	}
	l.tokens -= float64(n)
	var d time.Duration
	if l.tokens < 0 {
		d = time.Duration(-l.tokens / l.rate * float64(time.Second))
	}
	l.mu.Unlock()
	if d <= 0 {
		return nil
	}
	if l.sleep != nil {
		return l.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type reader struct {
	ctx context.Context
	r   io.Reader
	l   *Limiter
}

// Reader returns r throttled by l, reading in small steps so concurrent transfers interleave.
func (l *Limiter) Reader(ctx context.Context, r io.Reader) io.Reader { return reader{ctx, r, l} }

func (t reader) Read(p []byte) (int, error) {
	p = p[:min(len(p), 16<<10)]
	n, err := t.r.Read(p)
	if n > 0 {
		if werr := t.l.Wait(t.ctx, n); werr != nil {
			return n, werr
		}
	}
	return n, err
}
