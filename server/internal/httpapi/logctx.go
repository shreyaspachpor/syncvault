package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5/middleware"
)

// logFields is filled in as the request is understood: request_id first, then the caller's
// identity once the auth interceptor has verified it, so even the access-log line carries it.
type logFields struct {
	mu                          sync.Mutex
	requestID, userID, deviceID string
}

type logFieldsKey struct{}

func withLogFields(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := &logFields{requestID: middleware.GetReqID(r.Context())}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), logFieldsKey{}, f)))
	})
}

// SetIdentity attaches the authenticated user and device to every later log line of this request.
func SetIdentity(ctx context.Context, userID, deviceID string) {
	if f, ok := ctx.Value(logFieldsKey{}).(*logFields); ok {
		f.mu.Lock()
		f.userID, f.deviceID = userID, deviceID
		f.mu.Unlock()
	}
}

// NewLogHandler wraps h so records logged with a request context carry request_id, user_id and device_id.
func NewLogHandler(h slog.Handler) slog.Handler { return logHandler{h} }

type logHandler struct{ slog.Handler }

func (h logHandler) Handle(ctx context.Context, r slog.Record) error {
	if f, ok := ctx.Value(logFieldsKey{}).(*logFields); ok {
		f.mu.Lock()
		r.AddAttrs(slog.String("request_id", f.requestID))
		if f.userID != "" {
			r.AddAttrs(slog.String("user_id", f.userID), slog.String("device_id", f.deviceID))
		}
		f.mu.Unlock()
	}
	return h.Handler.Handle(ctx, r)
}

func (h logHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return logHandler{h.Handler.WithAttrs(as)}
}
func (h logHandler) WithGroup(n string) slog.Handler { return logHandler{h.Handler.WithGroup(n)} }
