package files

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
)

// ListVersions implements FileService.ListVersions (newest first; empty for folders).
func (s *Service) ListVersions(ctx context.Context, req *connect.Request[v1.ListVersionsRequest]) (*connect.Response[v1.ListVersionsResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	f, _, err := Load(ctx, s.q, id.UserID, req.Msg.GetFileId())
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	rows, err := s.q.ListVersions(ctx, f.ID)
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	out := &v1.ListVersionsResponse{}
	for _, r := range rows {
		out.Versions = append(out.Versions, &v1.FileVersion{
			VersionNo: r.VersionNo, Size: r.Size, ContentHash: r.ContentHash, Origin: r.Origin,
			DeviceName: r.DeviceName, CreatedAt: timestamppb.New(r.CreatedAt.Time),
		})
	}
	return connect.NewResponse(out), nil
}

// RestoreVersion implements FileService.RestoreVersion: a new version pointing at an old chunk list. Only
// rows move: the chunks are already stored, so neither storage nor used_bytes change.
func (s *Service) RestoreVersion(ctx context.Context, req *connect.Request[v1.RestoreVersionRequest]) (*connect.Response[v1.RestoreVersionResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.FileServiceRestoreVersionProcedure,
		func() (*v1.RestoreVersionResponse, error) {
			f, a, err := Load(ctx, s.q, id.UserID, m.GetFileId())
			if err != nil {
				return nil, err
			}
			if err := a.RequireWrite(); err != nil {
				return nil, err
			}
			if f.IsDir {
				return nil, invalid("folders have no versions")
			}
			out := &v1.RestoreVersionResponse{}
			var seq int64
			err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
				// The tree lock first (as CommitUpload does), then the row: same order everywhere, no deadlock.
				if err := q.LockNamespaceTree(ctx, f.NamespaceID); err != nil {
					return err
				}
				locked, err := q.LockFile(ctx, f.ID)
				if err != nil {
					return err
				}
				if locked.DeletedAt.Valid {
					return namespaces.NotFound()
				}
				old, err := q.GetVersion(ctx, db.GetVersionParams{FileID: f.ID, VersionNo: m.GetVersionNo()})
				if errors.Is(err, pgx.ErrNoRows) {
					return connect.NewError(connect.CodeNotFound, errors.New("no such version"))
				}
				if err != nil {
					return err
				}
				next := locked.CurrentVersion + 1
				vid, err := q.InsertVersion(ctx, db.InsertVersionParams{
					FileID: f.ID, VersionNo: next, Size: old.Size, ContentHash: old.ContentHash,
					CreatedByUser: id.UserID, CreatedByDevice: id.DeviceID, Origin: "restore",
				})
				if err != nil {
					return err
				}
				if err := q.CopyVersionChunks(ctx, db.CopyVersionChunksParams{NewVersionID: vid, OldVersionID: old.ID}); err != nil {
					return err
				}
				if err := q.AddVersionRefs(ctx, db.AddVersionRefsParams{VersionID: vid, NamespaceID: f.NamespaceID}); err != nil {
					return err
				}
				if err := q.SetCurrentVersion(ctx, db.SetCurrentVersionParams{ID: f.ID, VersionNo: next, Size: old.Size}); err != nil {
					return err
				}
				if seq, err = Changes(ctx, q, f.NamespaceID, []pgtype.UUID{f.ID}, "update", next, id.DeviceID); err != nil {
					return err
				}
				fi, err := q.GetFileInfo(ctx, f.ID)
				out.File, out.VersionNo = ToProto(fi), next
				return err
			})
			if err != nil {
				return nil, err
			}
			Publish(ctx, s.log, s.vk, f.NamespaceID, seq)
			return out, nil
		})
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}
