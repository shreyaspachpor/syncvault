package files

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/shreyaspachpor/syncvault/pkg/names"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
)

// TrashRetention is how long deleted items stay restorable (spec: 30 days).
const TrashRetention = 30 * 24 * time.Hour

// maxRestoreTries bounds the counter in a restored item's name when that name is taken too.
const maxRestoreTries = 20

func precondition(msg string) error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
}

// ListTrash implements FileService.ListTrash.
func (s *Service) ListTrash(ctx context.Context, req *connect.Request[v1.ListTrashRequest]) (*connect.Response[v1.ListTrashResponse], error) {
	res, err := s.listTrash(ctx, req.Msg)
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) listTrash(ctx context.Context, m *v1.ListTrashRequest) (*v1.ListTrashResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId())
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListTrash(ctx, a.NamespaceID)
	if err != nil {
		return nil, err
	}
	out := &v1.ListTrashResponse{}
	for _, r := range rows {
		f := r.FileInfo
		path := "/"
		if f.ParentID.Valid {
			// shortcut: one ancestor query per item; fine for a trash page, batch it if trashes grow large.
			crumbs, err := s.q.Breadcrumbs(ctx, f.ParentID)
			if err != nil {
				return nil, err
			}
			parts := make([]string, len(crumbs))
			for i, c := range crumbs {
				parts[i] = c.FileInfo.Name
			}
			path += strings.Join(parts, "/")
		}
		out.Items = append(out.Items, &v1.TrashItem{
			File:         ToProto(f),
			DeletedAt:    timestamppb.New(f.DeletedAt.Time),
			PurgeAt:      timestamppb.New(f.DeletedAt.Time.Add(TrashRetention)),
			OriginalPath: path,
		})
	}
	return out, nil
}

// RestoreFromTrash implements FileService.RestoreFromTrash.
func (s *Service) RestoreFromTrash(ctx context.Context, req *connect.Request[v1.RestoreFromTrashRequest]) (*connect.Response[v1.RestoreFromTrashResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.FileServiceRestoreFromTrashProcedure,
		func() (*v1.RestoreFromTrashResponse, error) {
			f, a, err := LoadAny(ctx, s.q, id.UserID, m.GetFileId())
			if err != nil {
				return nil, err
			}
			if err := a.RequireWrite(); err != nil {
				return nil, err
			}
			var out db.FileInfo
			var seq int64
			err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
				if err := q.LockNamespaceTree(ctx, a.NamespaceID); err != nil {
					return err
				}
				cur, err := q.GetFileInfoAny(ctx, f.ID) // re-read under the lock: a concurrent restore or purge may have won
				if errors.Is(err, pgx.ErrNoRows) {
					return namespaces.NotFound()
				}
				if err != nil {
					return err
				}
				if !cur.DeletedAt.Valid {
					return precondition("the item is not in the trash")
				}
				parent := cur.ParentID
				if parent.Valid { // a deleted parent stays in the trash; the item goes to the namespace root
					if _, err := q.GetFileInfo(ctx, parent); errors.Is(err, pgx.ErrNoRows) {
						parent = pgtype.UUID{}
					} else if err != nil {
						return err
					}
				}
				name, err := freeName(ctx, q, a.NamespaceID, parent, cur.Name)
				if err != nil {
					return err
				}
				ids, err := q.RestoreDescendants(ctx, db.RestoreDescendantsParams{ID: cur.ID, DeletedAt: cur.DeletedAt})
				if err != nil {
					return err
				}
				err = q.RestoreItem(ctx, db.RestoreItemParams{ID: cur.ID, ParentID: parent, Name: name})
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
					return NameTaken() // taken by a writer that doesn't take the namespace lock; a retry picks a new name
				}
				if err != nil {
					return err
				}
				if seq, err = Changes(ctx, q, a.NamespaceID, append([]pgtype.UUID{cur.ID}, ids...), "restore", 0, id.DeviceID); err != nil {
					return err
				}
				out, err = q.GetFileInfo(ctx, cur.ID)
				return err
			})
			if err != nil {
				return nil, err
			}
			Publish(ctx, s.log, s.vk, a.NamespaceID, seq)
			return &v1.RestoreFromTrashResponse{File: ToProto(out)}, nil
		})
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

// freeName returns name if no live sibling in parent has it, else the first free names.Restored.
func freeName(ctx context.Context, q *db.Queries, ns, parent pgtype.UUID, name string) (string, error) {
	at := time.Now()
	for n := 0; n <= maxRestoreTries; n++ {
		cand := name
		if n > 0 {
			cand = names.Restored(name, at, n)
		}
		used, err := q.NameInUse(ctx, db.NameInUseParams{NamespaceID: ns, ParentID: parent, Name: cand})
		if err != nil || !used {
			return cand, err
		}
	}
	return "", NameTaken()
}

// purge permanently deletes a trashed item and its trashed subtree (Delete with permanent=true).
func (s *Service) purge(ctx context.Context, caller auth.Identity, fileID string) error {
	f, a, err := LoadAny(ctx, s.q, caller.UserID, fileID)
	if err != nil {
		return err
	}
	if err := a.RequireWrite(); err != nil {
		return err
	}
	if !f.DeletedAt.Valid {
		return precondition("only items in the trash can be deleted permanently; delete it first")
	}
	var seq int64
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		if err := q.LockNamespaceTree(ctx, a.NamespaceID); err != nil {
			return err
		}
		ids, err := q.PurgeSubtree(ctx, f.ID)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return namespaces.NotFound() // restored or purged concurrently
		}
		seq, err = Changes(ctx, q, a.NamespaceID, ids, "delete", 0, caller.DeviceID)
		return err
	})
	if err == nil {
		Publish(ctx, s.log, s.vk, a.NamespaceID, seq)
	}
	return err
}

// Revive brings id and every deleted folder above it back from the trash, without the rest of their
// contents: an edit made elsewhere wins over a delete, and the folders are recreated around it. A revived
// item whose name a live sibling now holds gets a names.Restored name. The caller holds the namespace tree
// lock and writes the "restore" change rows for the returned ids, top-most last.
func Revive(ctx context.Context, q *db.Queries, ns, id pgtype.UUID) ([]pgtype.UUID, error) {
	var revived []pgtype.UUID
	for id.Valid {
		f, err := q.GetFileInfoAny(ctx, id)
		if err != nil {
			return nil, err // ErrNoRows: purged; the caller reports the item as gone
		}
		if !f.DeletedAt.Valid {
			break // a live ancestor means everything above is live too
		}
		name, err := freeName(ctx, q, ns, f.ParentID, f.Name)
		if err != nil {
			return nil, err
		}
		if err := q.RestoreItem(ctx, db.RestoreItemParams{ID: f.ID, ParentID: f.ParentID, Name: name}); err != nil {
			return nil, err
		}
		revived = append(revived, f.ID)
		id = f.ParentID
	}
	return revived, nil
}
