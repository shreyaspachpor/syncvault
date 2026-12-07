// Package realtime owns the Valkey connection: rate limits, presence and change fan-out between instances.
package realtime

import (
	"context"
	"sync"

	"github.com/valkey-io/valkey-go"
)

// Valkey connects on first use, so the server starts (and /readyz reports) while Valkey is down;
// valkey.NewClient itself fails fast when it cannot dial.
type Valkey struct {
	addr string
	mu   sync.Mutex
	c    valkey.Client
}

// NewValkey returns a lazily connecting client for addr (host:port).
func NewValkey(addr string) *Valkey { return &Valkey{addr: addr} }

// Client returns the shared client, dialing if no connection has been made yet.
func (v *Valkey) Client() (valkey.Client, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.c == nil {
		c, err := valkey.NewClient(valkey.ClientOption{InitAddress: []string{v.addr}})
		if err != nil {
			return nil, err
		}
		v.c = c
	}
	return v.c, nil
}

// Ping checks that Valkey answers.
func (v *Valkey) Ping(ctx context.Context) error {
	c, err := v.Client()
	if err != nil {
		return err
	}
	return c.Do(ctx, c.B().Ping().Build()).Error()
}

// Close releases the connection, if one was made.
func (v *Valkey) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.c != nil {
		v.c.Close()
	}
}
