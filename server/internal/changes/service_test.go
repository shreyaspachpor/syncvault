package changes

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"
)

func TestClientGone(t *testing.T) {
	live := context.Background()
	gone, cancel := context.WithCancel(live)
	cancel()
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want bool
	}{
		{live, errors.New("db down"), false},
		{live, connect.NewError(connect.CodeNotFound, errors.New("x")), false},
		{live, fmt.Errorf("send: %w", context.Canceled), true},
		{live, connect.NewError(connect.CodeCanceled, errors.New("x")), true},
		{gone, errors.New("write: broken pipe"), true},
	} {
		if got := clientGone(c.ctx, c.err); got != c.want {
			t.Errorf("clientGone(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}
