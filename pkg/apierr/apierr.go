// Package apierr attaches and reads the machine-readable reason of a Connect error (ErrorDetail), so clients
// can branch on, say, a stale vault key epoch without parsing messages.
package apierr

import (
	"errors"

	"connectrpc.com/connect"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// New returns a Connect error with a reason detail.
func New(code connect.Code, reason v1.ErrorReason, msg string) error {
	e := connect.NewError(code, errors.New(msg))
	if d, err := connect.NewErrorDetail(&v1.ErrorDetail{Reason: reason}); err == nil {
		e.AddDetail(d)
	}
	return e
}

// Reason returns the reason attached to err, or ERROR_REASON_UNSPECIFIED.
func Reason(err error) v1.ErrorReason {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return v1.ErrorReason_ERROR_REASON_UNSPECIFIED
	}
	for _, d := range ce.Details() {
		if m, err := d.Value(); err == nil {
			if ed, ok := m.(*v1.ErrorDetail); ok {
				return ed.GetReason()
			}
		}
	}
	return v1.ErrorReason_ERROR_REASON_UNSPECIFIED
}
