// Package quota enforces storage quotas: used_bytes counts the stored size of unique chunks in the namespaces a
// user owns, so uploads into a shared folder count against its owner.
package quota

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
)

// Exceeded is the QUOTA_EXCEEDED error.
func Exceeded() error {
	metrics.QuotaRejections.Inc()
	e := connect.NewError(connect.CodeResourceExhausted, errors.New("storage quota exceeded: free up space or ask the folder's owner to"))
	if d, err := connect.NewErrorDetail(&v1.ErrorDetail{Reason: v1.ErrorReason_ERROR_REASON_QUOTA_EXCEEDED}); err == nil {
		e.AddDetail(d)
	}
	return e
}

// Check fails with QUOTA_EXCEEDED when adding bytes would take the namespace owner over their quota. It is the
// early check at StartUpload; the commit charges the bytes and re-checks atomically (Charge).
func Check(ctx context.Context, q *db.Queries, ns pgtype.UUID, bytes int64) error {
	if bytes == 0 {
		return nil
	}
	u, err := q.GetQuota(ctx, ns)
	if err != nil {
		return err
	}
	if u.UsedBytes+bytes > u.QuotaBytes {
		return Exceeded()
	}
	return nil
}

// Charge adds bytes to the namespace owner's used_bytes inside the caller's transaction and fails with
// QUOTA_EXCEEDED, rolling the whole commit back, when that goes over the quota.
func Charge(ctx context.Context, q *db.Queries, ns pgtype.UUID, bytes int64) error {
	if bytes == 0 {
		return nil
	}
	over, err := q.AddUsedBytes(ctx, db.AddUsedBytesParams{NamespaceID: ns, Bytes: bytes})
	if err != nil {
		return err
	}
	if over {
		return Exceeded()
	}
	return nil
}
