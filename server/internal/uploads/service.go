// Package uploads implements UploadService: the spec's "Upload and commit" protocol. Clients send the ordered
// chunk list, upload only the chunks the namespace lacks straight to object storage, then commit atomically.
package uploads

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/compress"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/quota"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

// MaxFileSize is the largest file the service accepts (spec: 50 GiB).
const MaxFileSize = 50 << 30

// headConcurrency bounds parallel HeadObject calls when checking uploaded chunks.
const headConcurrency = 16

// Service implements syncvaultv1connect.UploadServiceHandler.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	blob storage.Blob
	vk   *realtime.Valkey
	log  *slog.Logger
	now  func() time.Time
}

// NewService returns the UploadService handler.
func NewService(pool *pgxpool.Pool, blob storage.Blob, vk *realtime.Valkey, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), blob: blob, vk: vk, log: log, now: time.Now}
}

// chunkRef is one entry of upload_sessions.chunk_list, in file order.
type chunkRef struct {
	Hash       string `json:"hash"`
	Size       int64  `json:"size"`
	Encoding   string `json:"encoding"`
	StoredSize int64  `json:"stored_size"`
	Checksum   string `json:"checksum_sha256"`
}

func invalid(format string, a ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, a...))
}

func precondition(msg string) error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
}

func rotationRequired() error {
	return files.ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_ROTATION_REQUIRED,
		"a member left this vault; rotate its key before uploading")
}

func staleEpoch() error {
	return files.ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH,
		"the vault key was rotated; fetch the new key and upload again")
}

// validateChunks checks every ChunkRef and that the sizes add up to the file size.
// In an encrypted namespace (a vault) the client encrypts before uploading and never compresses, so a chunk is
// stored raw at its plaintext size plus the cipher overhead; the server cannot check more than that.
func validateChunks(in []*v1.ChunkRef, size int64, encrypted bool) ([]chunkRef, error) {
	if size < 0 || size > MaxFileSize {
		return nil, invalid("size must be between 0 and 50 GiB")
	}
	refs := make([]chunkRef, len(in))
	first := map[string]chunkRef{}
	var total int64
	overhead := int64(0)
	if encrypted {
		overhead = crypto.Overhead
	}
	for i, c := range in {
		r := chunkRef{Hash: c.GetHash(), Size: c.GetSize(), Encoding: c.GetEncoding(), StoredSize: c.GetStoredSize(), Checksum: c.GetChecksumSha256()}
		if _, err := hashing.Parse(r.Hash); err != nil {
			return nil, invalid("chunk %d: hash must be 64 lowercase hex characters", i)
		}
		if r.Size < 1 || r.Size > chunker.MaxSize {
			return nil, invalid("chunk %d: size must be between 1 byte and 4 MiB", i)
		}
		if encrypted && r.Encoding != compress.Raw {
			return nil, invalid("chunk %d: vault chunks are encrypted on the client and never compressed", i)
		}
		switch r.Encoding {
		case compress.Raw:
			if r.StoredSize != r.Size+overhead {
				return nil, invalid("chunk %d: a raw chunk's stored_size must equal its size (plus encryption overhead in a vault)", i)
			}
		case compress.Zstd:
			if r.StoredSize < 1 || r.StoredSize*100 > r.Size*95 { // the same 5% rule as compress.Encode
				return nil, invalid("chunk %d: zstd is only allowed when it saves at least 5%%", i)
			}
		default:
			return nil, invalid("chunk %d: encoding must be raw or zstd", i)
		}
		if sum, err := base64.StdEncoding.DecodeString(r.Checksum); err != nil || len(sum) != 32 {
			return nil, invalid("chunk %d: checksum_sha256 must be a base64 SHA-256", i)
		}
		if prev, ok := first[r.Hash]; ok && prev != r {
			return nil, invalid("chunk %d: the same hash appears with different sizes or encodings", i)
		} else if !ok {
			first[r.Hash] = r
		}
		total += r.Size
		refs[i] = r
	}
	if total != size {
		return nil, invalid("chunk sizes add up to %d bytes, not %d", total, size)
	}
	return refs, nil
}

// distinct returns the first ref of each hash, in file order.
func distinct(refs []chunkRef) []chunkRef {
	seen := map[string]bool{}
	var out []chunkRef
	for _, r := range refs {
		if !seen[r.Hash] {
			seen[r.Hash] = true
			out = append(out, r)
		}
	}
	return out
}

// notStored returns the refs whose hash has no chunks row in the namespace yet.
func (s *Service) notStored(ctx context.Context, q *db.Queries, ns pgtype.UUID, refs []chunkRef) ([]chunkRef, error) {
	hashes := make([]string, len(refs))
	for i, r := range refs {
		hashes[i] = r.Hash
	}
	have, err := q.ExistingChunks(ctx, db.ExistingChunksParams{NamespaceID: ns, Hashes: hashes})
	if err != nil {
		return nil, err
	}
	stored := map[string]bool{}
	for _, h := range have {
		stored[h] = true
	}
	var out []chunkRef
	for _, r := range refs {
		if !stored[r.Hash] {
			out = append(out, r)
		}
	}
	return out, nil
}

// heads looks up the objects of refs in parallel; absent objects are missing from the result map.
func (s *Service) heads(ctx context.Context, ns string, refs []chunkRef) (map[string]storage.Object, error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		sem  = make(chan struct{}, headConcurrency)
		out  = map[string]storage.Object{}
		fail error
	)
	for _, r := range refs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			o, err := s.blob.Head(ctx, storage.Key(ns, r.Hash))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				out[r.Hash] = o
			case !errors.Is(err, storage.ErrNotFound) && fail == nil:
				fail = err
			}
		}()
	}
	wg.Wait()
	return out, fail
}

// presign returns a ChunkUpload for each ref.
func (s *Service) presign(ctx context.Context, ns string, refs []chunkRef) ([]*v1.ChunkUpload, error) {
	out := make([]*v1.ChunkUpload, 0, len(refs))
	for _, r := range refs {
		url, headers, err := s.blob.PresignPut(ctx, storage.Key(ns, r.Hash), r.Encoding, r.Checksum, files.URLTTL)
		if err != nil {
			return nil, err
		}
		out = append(out, &v1.ChunkUpload{Hash: r.Hash, Url: url, Headers: headers})
	}
	return out, nil
}

// StartUpload implements UploadService.StartUpload (spec steps 1–2).
func (s *Service) StartUpload(ctx context.Context, req *connect.Request[v1.StartUploadRequest]) (*connect.Response[v1.StartUploadResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := files.Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.UploadServiceStartUploadProcedure,
		func() (*v1.StartUploadResponse, error) { return s.start(ctx, id, m) })
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) start(ctx context.Context, id auth.Identity, m *v1.StartUploadRequest) (*v1.StartUploadResponse, error) {
	var err error
	p := db.CreateUploadSessionParams{UserID: id.UserID, DeviceID: id.DeviceID, BaseVersion: m.GetBaseVersion(), Size: m.GetSize()}
	var a namespaces.Access
	if m.GetFileId() != "" {
		f, fa, err := files.LoadAny(ctx, s.q, id.UserID, m.GetFileId()) // a deleted file: the edit revives it
		if err != nil {
			return nil, err
		}
		if f.IsDir {
			return nil, invalid("cannot upload content to a folder")
		}
		if m.GetNamespaceId() != "" && m.GetNamespaceId() != f.NamespaceID.String() {
			return nil, namespaces.NotFound()
		}
		a, p.FileID = fa, f.ID
	} else {
		if a, err = namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId()); err != nil {
			return nil, err
		}
		if p.Name, err = files.CleanName(m.GetName()); err != nil {
			return nil, err
		}
		if p.ParentID, err = files.FolderAny(ctx, s.q, id.UserID, a, m.GetParentId()); err != nil {
			return nil, err
		}
	}
	if err := a.RequireWrite(); err != nil {
		return nil, err
	}
	p.NamespaceID = a.NamespaceID
	ep, err := s.q.GetNamespaceEpoch(ctx, a.NamespaceID)
	if err != nil {
		return nil, err
	}
	encrypted := ep.Encrypted
	if encrypted {
		if ep.RotationRequired {
			return nil, rotationRequired()
		}
		// A client that has not seen the latest rotation must fetch the new key first (ADR 0012).
		if int64(m.GetKeyEpoch()) != int64(ep.KeyEpoch) {
			return nil, staleEpoch()
		}
		p.KeyEpoch = ep.KeyEpoch
	}
	refs, err := validateChunks(m.GetChunks(), m.GetSize(), encrypted)
	if err != nil {
		return nil, err
	}
	if p.ChunkList, err = json.Marshal(refs); err != nil {
		return nil, err
	}
	missing, err := s.notStored(ctx, s.q, a.NamespaceID, distinct(refs))
	if err != nil {
		return nil, err
	}
	var need int64
	for _, r := range missing {
		need += r.StoredSize
	}
	if err := quota.Check(ctx, s.q, a.NamespaceID, need); err != nil {
		return nil, err
	}
	urls, err := s.presign(ctx, a.NamespaceID.String(), missing)
	if err != nil {
		return nil, err
	}
	sess, err := s.q.CreateUploadSession(ctx, p)
	if err != nil {
		return nil, err
	}
	return &v1.StartUploadResponse{SessionId: sess.ID.String(), Missing: urls, ExpiresAt: timestamppb.New(sess.ExpiresAt.Time)}, nil
}

// session loads one of the caller's upload sessions.
func (s *Service) session(ctx context.Context, q *db.Queries, user pgtype.UUID, id string, lock bool) (db.UploadSession, error) {
	var sid pgtype.UUID
	if sid.Scan(id) != nil {
		return db.UploadSession{}, connect.NewError(connect.CodeNotFound, errors.New("upload session not found"))
	}
	var sess db.UploadSession
	var err error
	if lock {
		sess, err = q.LockUploadSession(ctx, db.LockUploadSessionParams{ID: sid, UserID: user})
	} else {
		sess, err = q.GetUploadSession(ctx, db.GetUploadSessionParams{ID: sid, UserID: user})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return sess, connect.NewError(connect.CodeNotFound, errors.New("upload session not found"))
	}
	return sess, err
}

// GetUploadSession implements UploadService.GetUploadSession: what still has to be uploaded, with fresh URLs.
func (s *Service) GetUploadSession(ctx context.Context, req *connect.Request[v1.GetUploadSessionRequest]) (*connect.Response[v1.GetUploadSessionResponse], error) {
	res, err := s.getSession(ctx, req.Msg.GetSessionId())
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) getSession(ctx context.Context, sid string) (*v1.GetUploadSessionResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	sess, err := s.session(ctx, s.q, id.UserID, sid, false)
	if err != nil {
		return nil, err
	}
	out := &v1.GetUploadSessionResponse{SessionId: sess.ID.String(), Status: sess.Status, ExpiresAt: timestamppb.New(sess.ExpiresAt.Time)}
	if sess.Status != "open" {
		return out, nil
	}
	if s.now().After(sess.ExpiresAt.Time) {
		return nil, precondition("upload session expired; start a new upload")
	}
	if _, err := namespaces.Of(ctx, s.q, id.UserID, sess.NamespaceID); err != nil {
		return nil, err
	}
	missing, err := s.stillMissing(ctx, sess)
	if err != nil {
		return nil, err
	}
	if out.Missing, err = s.presign(ctx, sess.NamespaceID.String(), missing); err != nil {
		return nil, err
	}
	return out, nil
}

// stillMissing returns the session's distinct chunks that are neither recorded nor present in storage.
func (s *Service) stillMissing(ctx context.Context, sess db.UploadSession) ([]chunkRef, error) {
	var refs []chunkRef
	if err := json.Unmarshal(sess.ChunkList, &refs); err != nil {
		return nil, err
	}
	candidates, err := s.notStored(ctx, s.q, sess.NamespaceID, distinct(refs))
	if err != nil {
		return nil, err
	}
	objs, err := s.heads(ctx, sess.NamespaceID.String(), candidates)
	if err != nil {
		return nil, err
	}
	var missing []chunkRef
	for _, r := range candidates {
		if _, ok := objs[r.Hash]; !ok {
			missing = append(missing, r)
		}
	}
	return missing, nil
}

// AbortUpload implements UploadService.AbortUpload. Uploaded objects stay until orphan cleanup (CP9).
func (s *Service) AbortUpload(ctx context.Context, req *connect.Request[v1.AbortUploadRequest]) (*connect.Response[v1.AbortUploadResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		sess, err := s.session(ctx, q, id.UserID, req.Msg.GetSessionId(), true)
		switch {
		case err != nil:
			return err
		case sess.Status == "committed":
			return precondition("upload session already committed")
		case sess.Status == "aborted":
			return nil
		}
		return q.FinishUploadSession(ctx, db.FinishUploadSessionParams{ID: sess.ID, Status: "aborted"})
	})
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.AbortUploadResponse{}), nil
}
