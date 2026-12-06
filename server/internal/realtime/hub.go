package realtime

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valkey-io/valkey-go"
)

// Valkey channels (spec "Valkey keys"): ns:{id}:changed carries the namespace's latest seq;
// device:{id}:revoked tells every instance to close that device's streams.
func changedChannel(ns string) string  { return "ns:" + ns + ":changed" }
func revokedChannel(dev string) string { return "device:" + dev + ":revoked" }
func presenceKey(dev string) string    { return "presence:device:" + dev }

// MerkleKey is the Valkey hash caching a namespace's folder hashes (see the changes package).
func MerkleKey(ns string) string { return "merkle:" + ns }

const (
	changedPattern = "ns:*:changed"
	revokedPattern = "device:*:revoked"
	presenceTTL    = 60 * time.Second
)

// PublishChange drops the namespace's cached folder hashes and tells every server instance that it reached seq.
func (v *Valkey) PublishChange(ctx context.Context, ns string, seq int64) error {
	c, err := v.Client()
	if err != nil {
		return err
	}
	for _, r := range c.DoMulti(ctx,
		c.B().Del().Key(MerkleKey(ns)).Build(),
		c.B().Publish().Channel(changedChannel(ns)).Message(strconv.FormatInt(seq, 10)).Build()) {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return nil
}

// PublishRevoked tells every server instance to close the device's open streams.
func (v *Valkey) PublishRevoked(ctx context.Context, device string) error {
	c, err := v.Client()
	if err != nil {
		return err
	}
	return c.Do(ctx, c.B().Publish().Channel(revokedChannel(device)).Message("1").Build()).Error()
}

// TouchPresence marks the device online for 60 s.
func (v *Valkey) TouchPresence(ctx context.Context, device string) error {
	c, err := v.Client()
	if err != nil {
		return err
	}
	return c.Do(ctx, c.B().Set().Key(presenceKey(device)).Value("1").Ex(presenceTTL).Build()).Error()
}

// Hub holds this instance's single Valkey subscription and fans events out to its open streams.
// It never blocks on a slow stream: each stream keeps only the latest seq per namespace.
type Hub struct {
	vk   *Valkey
	log  *slog.Logger
	once sync.Once
	open atomic.Int64

	mu    sync.Mutex
	subs  map[*Sub]struct{}
	ready chan struct{} // closed while subscribed; replaced after a disconnect
}

// NewHub returns a hub; the subscription starts with the first stream.
func NewHub(vk *Valkey, log *slog.Logger) *Hub {
	return &Hub{vk: vk, log: log, subs: map[*Sub]struct{}{}, ready: make(chan struct{})}
}

// Sub is one open stream's view of the hub.
type Sub struct {
	device  string
	nss     map[string]bool
	notify  chan struct{} // capacity 1: "pending has something"
	revoked chan struct{}
	mu      sync.Mutex
	pending map[string]int64
	closed  bool
}

// Notify is signalled when Take has something.
func (s *Sub) Notify() <-chan struct{} { return s.notify }

// Revoked is closed when the stream's device is revoked on any instance.
func (s *Sub) Revoked() <-chan struct{} { return s.revoked }

// Take returns and clears the latest seq per changed namespace.
func (s *Sub) Take() map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending
	s.pending = map[string]int64{}
	return p
}

func (s *Sub) push(ns string, seq int64) {
	s.mu.Lock()
	if seq > s.pending[ns] {
		s.pending[ns] = seq
	}
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Sub) revoke() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.revoked)
	}
}

// Open counts streams open on this instance (exported as a gauge in CP9).
func (h *Hub) Open() int64 { return h.open.Load() }

// Subscribe registers a stream for device watching nss. It waits until the Valkey subscription is live, so
// nothing committed after it returns can be missed. Call the returned func when the stream ends.
func (h *Hub) Subscribe(ctx context.Context, device string, nss []string) (*Sub, func(), error) {
	h.once.Do(func() { go h.run() })
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	select {
	case <-ready:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	s := &Sub{device: device, nss: map[string]bool{}, notify: make(chan struct{}, 1), revoked: make(chan struct{}), pending: map[string]int64{}}
	for _, ns := range nss {
		s.nss[ns] = true
	}
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	h.open.Add(1)
	return s, func() {
		h.mu.Lock()
		delete(h.subs, s)
		h.mu.Unlock()
		h.open.Add(-1)
	}, nil
}

func (h *Hub) dispatch(m valkey.PubSubMessage) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ns, ok := between(m.Channel, "ns:", ":changed"); ok {
		seq, err := strconv.ParseInt(m.Message, 10, 64)
		if err != nil {
			return
		}
		for s := range h.subs {
			if s.nss[ns] {
				s.push(ns, seq)
			}
		}
	} else if dev, ok := between(m.Channel, "device:", ":revoked"); ok {
		for s := range h.subs {
			if s.device == dev {
				s.revoke()
			}
		}
	}
}

func between(s, prefix, suffix string) (string, bool) {
	s, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return "", false
	}
	return strings.CutSuffix(s, suffix)
}

// run keeps one pattern subscription alive for the life of the Valkey client, reconnecting with backoff.
func (h *Hub) run() {
	backoff := 100 * time.Millisecond
	for {
		err := h.subscribeOnce()
		if errors.Is(err, valkey.ErrClosing) {
			return
		}
		h.log.Warn("valkey subscription lost", "err", err)
		h.mu.Lock()
		select {
		case <-h.ready: // was ready: streams subscribing from now on wait for the next connection
			h.ready = make(chan struct{})
		default:
		}
		h.mu.Unlock()
		time.Sleep(backoff)
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (h *Hub) subscribeOnce() error {
	c, err := h.vk.Client()
	if err != nil {
		return err
	}
	dc, cancel := c.Dedicate()
	defer cancel()
	var confirmed atomic.Int32
	wait := dc.SetPubSubHooks(valkey.PubSubHooks{
		OnMessage: h.dispatch,
		OnSubscription: func(s valkey.PubSubSubscription) {
			if s.Kind == "psubscribe" && confirmed.Add(1) == 2 {
				h.mu.Lock()
				close(h.ready)
				h.mu.Unlock()
			}
		},
	})
	if err := dc.Do(context.Background(), dc.B().Psubscribe().Pattern(changedPattern, revokedPattern).Build()).Error(); err != nil {
		return err
	}
	return <-wait
}
