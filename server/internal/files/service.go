// Package files implements FileService: browsing and editing a namespace's file tree, name validation,
// and the idempotency helper shared with UploadService.
package files

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

// URLTTL is how long presigned chunk URLs stay valid (spec: 15 minutes).
const URLTTL = 15 * time.Minute

// Service implements syncvaultv1connect.FileServiceHandler.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	blob storage.Blob
	vk   *realtime.Valkey
	log  *slog.Logger
}

// NewService returns the FileService handler.
func NewService(pool *pgxpool.Pool, blob storage.Blob, vk *realtime.Valkey, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), blob: blob, vk: vk, log: log}
}

// Changes appends change_log rows for ids in the caller's transaction, which must hold the namespace tree lock
// (that keeps seq order equal to commit order within a namespace). It returns the highest new seq.
func Changes(ctx context.Context, q *db.Queries, ns pgtype.UUID, ids []pgtype.UUID, action string, version int64, device pgtype.UUID) (int64, error) {
	return q.AppendChanges(ctx, db.AppendChangesParams{NamespaceID: ns, FileIds: ids, Action: action, VersionNo: version, ActorDeviceID: device})
}

// Publish tells watching devices that ns reached seq, after the commit. A failure only delays them until
// their next poll, so it is logged, not returned.
func Publish(ctx context.Context, log *slog.Logger, vk *realtime.Valkey, ns pgtype.UUID, seq int64) {
	if seq == 0 {
		return
	}
	if err := vk.PublishChange(ctx, ns.String(), seq); err != nil {
		log.WarnContext(ctx, "publish change failed", "err", err)
	}
}

// Fail passes Connect errors through and hides anything else behind a logged Internal error.
func Fail(ctx context.Context, log *slog.Logger, err error) error {
	if ce := (*connect.Error)(nil); errors.As(err, &ce) {
		return ce
	}
	return auth.Internal(ctx, log, err)
}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }

// ToProto converts a file_info row.
func ToProto(f db.FileInfo) *v1.FileInfo {
	out := &v1.FileInfo{
		Id: f.ID.String(), NamespaceId: f.NamespaceID.String(), Name: f.Name, IsDir: f.IsDir, Size: f.Size,
		CurrentVersion: f.CurrentVersion, ContentHash: f.ContentHash,
		CreatedAt: timestamppb.New(f.CreatedAt.Time), ModifiedAt: timestamppb.New(f.ModifiedAt.Time),
	}
	if f.ParentID.Valid {
		out.ParentId = f.ParentID.String()
	}
	if f.MountNamespaceID.Valid {
		out.MountNamespaceId = f.MountNamespaceID.String()
	}
	return out
}

// Load returns a live file the caller can see, with their access to its namespace.
func Load(ctx context.Context, q *db.Queries, user pgtype.UUID, id string) (db.FileInfo, namespaces.Access, error) {
	return load(ctx, q, q.GetFileInfo, user, id)
}

// LoadAny is Load that also finds items in the trash.
func LoadAny(ctx context.Context, q *db.Queries, user pgtype.UUID, id string) (db.FileInfo, namespaces.Access, error) {
	return load(ctx, q, q.GetFileInfoAny, user, id)
}

func load(ctx context.Context, q *db.Queries, get func(context.Context, pgtype.UUID) (db.FileInfo, error), user pgtype.UUID, id string) (db.FileInfo, namespaces.Access, error) {
	var fid pgtype.UUID
	if fid.Scan(id) != nil {
		return db.FileInfo{}, namespaces.Access{}, namespaces.NotFound()
	}
	f, err := get(ctx, fid)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, namespaces.Access{}, namespaces.NotFound()
	}
	if err != nil {
		return f, namespaces.Access{}, err
	}
	a, err := namespaces.Of(ctx, q, user, f.NamespaceID)
	return f, a, err
}

// Folder resolves an optional parent folder id inside namespace a: empty means the namespace root.
func Folder(ctx context.Context, q *db.Queries, user pgtype.UUID, a namespaces.Access, id string) (pgtype.UUID, error) {
	return folder(ctx, q, user, a, id, Load)
}

// FolderAny is Folder that also accepts a folder in the trash (an upload into it revives it).
func FolderAny(ctx context.Context, q *db.Queries, user pgtype.UUID, a namespaces.Access, id string) (pgtype.UUID, error) {
	return folder(ctx, q, user, a, id, LoadAny)
}

func folder(ctx context.Context, q *db.Queries, user pgtype.UUID, a namespaces.Access, id string,
	load func(context.Context, *db.Queries, pgtype.UUID, string) (db.FileInfo, namespaces.Access, error)) (pgtype.UUID, error) {
	if id == "" {
		return pgtype.UUID{}, nil
	}
	f, _, err := load(ctx, q, user, id)
	if err != nil {
		return pgtype.UUID{}, err
	}
	if f.MountNamespaceID.Valid {
		return pgtype.UUID{}, invalid("that is a shared folder: open it and add items inside it instead")
	}
	if f.NamespaceID != a.NamespaceID {
		return pgtype.UUID{}, invalid("the folder is in another namespace")
	}
	if !f.IsDir {
		return pgtype.UUID{}, invalid("the parent is not a folder")
	}
	return f.ID, nil
}

// lockLiveParent takes the namespace tree lock and checks that parent (if any) is still live. Every write that
// adds a child to a folder goes through it, as does Delete, so no live item ends up under a deleted folder.
func lockLiveParent(ctx context.Context, q *db.Queries, ns, parent pgtype.UUID) error {
	if err := q.LockNamespaceTree(ctx, ns); err != nil {
		return err
	}
	if !parent.Valid {
		return nil
	}
	_, err := q.GetFileInfo(ctx, parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("the destination folder was deleted"))
	}
	return err
}

// ListFolder implements FileService.ListFolder.
func (s *Service) ListFolder(ctx context.Context, req *connect.Request[v1.ListFolderRequest]) (*connect.Response[v1.ListFolderResponse], error) {
	res, err := s.listFolder(ctx, req.Msg)
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) listFolder(ctx context.Context, m *v1.ListFolderRequest) (*v1.ListFolderResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	var a namespaces.Access
	var parent pgtype.UUID
	if m.GetFolderId() == "" {
		if a, err = namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId()); err != nil {
			return nil, err
		}
	} else {
		f, fa, err := Load(ctx, s.q, id.UserID, m.GetFolderId())
		if err != nil {
			return nil, err
		}
		if !f.IsDir {
			return nil, invalid("not a folder")
		}
		switch {
		case f.MountNamespaceID.Valid: // opening a mount lists the top of the shared namespace
			if a, err = namespaces.Of(ctx, s.q, id.UserID, f.MountNamespaceID); err != nil {
				return nil, err
			}
		case m.GetNamespaceId() != "" && m.GetNamespaceId() != f.NamespaceID.String():
			return nil, namespaces.NotFound()
		default:
			a, parent = fa, f.ID
		}
	}
	rows, err := s.q.ListFolder(ctx, db.ListFolderParams{NamespaceID: a.NamespaceID, ParentID: parent})
	if err != nil {
		return nil, err
	}
	out := &v1.ListFolderResponse{}
	for _, r := range rows {
		out.Entries = append(out.Entries, ToProto(r))
	}
	if parent.Valid {
		crumbs, err := s.q.Breadcrumbs(ctx, parent)
		if err != nil {
			return nil, err
		}
		for _, c := range crumbs {
			out.Path = append(out.Path, ToProto(c.FileInfo))
		}
	}
	return out, nil
}

// Stat implements FileService.Stat.
func (s *Service) Stat(ctx context.Context, req *connect.Request[v1.StatRequest]) (*connect.Response[v1.StatResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	f, _, err := Load(ctx, s.q, id.UserID, req.Msg.GetFileId())
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.StatResponse{File: ToProto(f)}), nil
}

// CreateFolder implements FileService.CreateFolder.
func (s *Service) CreateFolder(ctx context.Context, req *connect.Request[v1.CreateFolderRequest]) (*connect.Response[v1.CreateFolderResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.FileServiceCreateFolderProcedure,
		func() (*v1.CreateFolderResponse, error) {
			a, err := namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId())
			if err != nil {
				return nil, err
			}
			if err := a.RequireWrite(); err != nil {
				return nil, err
			}
			name, err := CleanName(m.GetName())
			if err != nil {
				return nil, err
			}
			parent, err := Folder(ctx, s.q, id.UserID, a, m.GetParentId())
			if err != nil {
				return nil, err
			}
			var f db.FileInfo
			var seq int64
			err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
				if err := lockLiveParent(ctx, q, a.NamespaceID, parent); err != nil {
					return err
				}
				fid, err := q.InsertFile(ctx, db.InsertFileParams{NamespaceID: a.NamespaceID, ParentID: parent, Name: name, IsDir: true})
				if errors.Is(err, pgx.ErrNoRows) {
					return NameTaken()
				}
				if err != nil {
					return err
				}
				if seq, err = Changes(ctx, q, a.NamespaceID, []pgtype.UUID{fid}, "create", 0, id.DeviceID); err != nil {
					return err
				}
				f, err = q.GetFileInfo(ctx, fid)
				return err
			})
			if err != nil {
				return nil, err
			}
			Publish(ctx, s.log, s.vk, a.NamespaceID, seq)
			return &v1.CreateFolderResponse{Folder: ToProto(f)}, nil
		})
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

// Move implements FileService.Move: rename and/or move, within a namespace or into another one (moveAcross).
func (s *Service) Move(ctx context.Context, req *connect.Request[v1.MoveRequest]) (*connect.Response[v1.MoveResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.FileServiceMoveProcedure,
		func() (*v1.MoveResponse, error) {
			f, a, err := Load(ctx, s.q, id.UserID, m.GetFileId())
			if err != nil {
				return nil, err
			}
			if err := a.RequireWrite(); err != nil {
				return nil, err
			}
			name := f.Name
			if m.GetNewName() != "" {
				if name, err = CleanName(m.GetNewName()); err != nil {
					return nil, err
				}
			}
			dst, parent, err := Destination(ctx, s.q, id.UserID, a, m.GetNewParentId(), m.GetNewNamespaceId())
			if err != nil {
				return nil, err
			}
			if dst.NamespaceID != a.NamespaceID {
				out, err := s.moveAcross(ctx, id, f, a, dst, parent, name)
				if err != nil {
					return nil, err
				}
				return &v1.MoveResponse{File: ToProto(out)}, nil
			}
			var out db.FileInfo
			var seq int64
			err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
				if err := lockLiveParent(ctx, q, a.NamespaceID, parent); err != nil {
					return err
				}
				if f.IsDir && parent.Valid {
					inside, err := q.IsInSubtree(ctx, db.IsInSubtreeParams{Folder: f.ID, Candidate: parent})
					if err != nil {
						return err
					}
					if inside {
						return invalid("a folder cannot be moved into itself")
					}
				}
				err := q.MoveFile(ctx, db.MoveFileParams{ID: f.ID, ParentID: parent, Name: name})
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
					return NameTaken()
				}
				if err != nil {
					return err
				}
				out, err = q.GetFileInfo(ctx, f.ID)
				if errors.Is(err, pgx.ErrNoRows) {
					return namespaces.NotFound() // deleted concurrently
				}
				if err != nil {
					return err
				}
				seq, err = Changes(ctx, q, a.NamespaceID, []pgtype.UUID{f.ID}, "move", 0, id.DeviceID)
				return err
			})
			if err != nil {
				return nil, err
			}
			Publish(ctx, s.log, s.vk, a.NamespaceID, seq)
			return &v1.MoveResponse{File: ToProto(out)}, nil
		})
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

// Delete implements FileService.Delete: soft-deletes the item and its subtree.
func (s *Service) Delete(ctx context.Context, req *connect.Request[v1.DeleteRequest]) (*connect.Response[v1.DeleteResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.FileServiceDeleteProcedure,
		func() (*v1.DeleteResponse, error) {
			if m.GetPermanent() {
				return &v1.DeleteResponse{}, s.purge(ctx, id, m.GetFileId())
			}
			f, a, err := Load(ctx, s.q, id.UserID, m.GetFileId())
			if err != nil {
				return nil, err
			}
			if err := a.RequireWrite(); err != nil {
				return nil, err
			}
			// Under the namespace lock, so nothing can be created or moved into the subtree while it is deleted.
			var seq int64
			err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
				if err := q.LockNamespaceTree(ctx, a.NamespaceID); err != nil {
					return err
				}
				ids, err := q.SoftDeleteSubtree(ctx, f.ID)
				if err != nil {
					return err
				}
				seq, err = Changes(ctx, q, a.NamespaceID, ids, "delete", 0, id.DeviceID)
				return err
			})
			if err != nil {
				return nil, err
			}
			Publish(ctx, s.log, s.vk, a.NamespaceID, seq)
			return &v1.DeleteResponse{}, nil
		})
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

// GetDownloadPlan implements FileService.GetDownloadPlan.
func (s *Service) GetDownloadPlan(ctx context.Context, req *connect.Request[v1.GetDownloadPlanRequest]) (*connect.Response[v1.GetDownloadPlanResponse], error) {
	res, err := s.downloadPlan(ctx, req.Msg)
	if err != nil {
		return nil, Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) downloadPlan(ctx context.Context, m *v1.GetDownloadPlanRequest) (*v1.GetDownloadPlanResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	f, _, err := Load(ctx, s.q, id.UserID, m.GetFileId())
	if err != nil {
		return nil, err
	}
	if f.IsDir {
		return nil, invalid("folders have no content to download")
	}
	ver := m.GetVersionNo()
	if ver == 0 {
		ver = f.CurrentVersion
	}
	ok, err := s.q.VersionExists(ctx, db.VersionExistsParams{FileID: f.ID, VersionNo: ver})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such version"))
	}
	rows, err := s.q.GetVersionChunks(ctx, db.GetVersionChunksParams{NamespaceID: f.NamespaceID, FileID: f.ID, VersionNo: ver})
	if err != nil {
		return nil, err
	}
	out := &v1.GetDownloadPlanResponse{File: ToProto(f), VersionNo: ver}
	for _, r := range rows {
		url, err := s.blob.PresignGet(ctx, r.StorageKey, URLTTL)
		if err != nil {
			return nil, err
		}
		metrics.BytesDownloaded.Add(float64(r.Length)) // plaintext size; the stored object is at most this big
		metrics.BytesDownloaded.Add(float64(r.Length)) // plaintext size; the stored object is at most this big
		out.Chunks = append(out.Chunks, &v1.ChunkDownload{Hash: r.ChunkHash, Offset: r.Offset, Length: r.Length, Encoding: r.Encoding, Url: url})
	}
	return out, nil
}
