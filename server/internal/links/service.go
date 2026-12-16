// Package links implements LinkService and the public link pages at /s/{token} (spec "Public links"). A link's
// token is 32 random bytes, base64url, shown once at creation; only its SHA-256 is stored.
package links

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
)

// maxPassword bounds link passwords (argon2id input).
const maxPassword = 1024

// Service implements syncvaultv1connect.LinkServiceHandler.
type Service struct {
	q   *db.Queries
	log *slog.Logger
}

// NewService returns the LinkService handler.
func NewService(pool *pgxpool.Pool, log *slog.Logger) *Service {
	return &Service{q: db.New(pool), log: log}
}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }

// HashToken is how tokens are looked up: only this digest is stored.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func linkProto(r db.ListLinksRow) *v1.Link {
	l := &v1.Link{
		Id: r.ID.String(), FileId: r.FileID.String(), FileName: r.FileName, IsDir: r.IsDir, HasPassword: r.HasPassword,
		MaxDownloads: r.MaxDownloads, DownloadCount: r.DownloadCount, CreatedAt: timestamppb.New(r.CreatedAt.Time), Revoked: r.Revoked,
	}
	if r.ExpiresAt.Valid {
		l.ExpiresAt = timestamppb.New(r.ExpiresAt.Time)
	}
	return l
}

// CreateLink implements LinkService.CreateLink. Owners and editors may publish; viewers may not.
// The idempotency key is ignored on purpose: replaying the stored response would store the token in plain text.
// A retried create makes a second link, and the first one's token was never seen by anyone.
func (s *Service) CreateLink(ctx context.Context, req *connect.Request[v1.CreateLinkRequest]) (*connect.Response[v1.CreateLinkResponse], error) {
	res, err := s.create(ctx, req.Msg)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) create(ctx context.Context, m *v1.CreateLinkRequest) (*v1.CreateLinkResponse, error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	f, a, err := files.Load(ctx, s.q, id.UserID, m.GetFileId())
	if err != nil {
		return nil, err
	}
	if f.MountNamespaceID.Valid { // a mount publishes the shared folder: the caller's role there decides
		if a, err = namespaces.Of(ctx, s.q, id.UserID, f.MountNamespaceID); err != nil {
			return nil, err
		}
	}
	if err := a.RequireWrite(); err != nil {
		return nil, err
	}
	ns := f.NamespaceID
	if f.MountNamespaceID.Valid {
		ns = f.MountNamespaceID
	}
	if enc, err := s.q.IsNamespaceEncrypted(ctx, ns); err != nil {
		return nil, err
	} else if enc {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("public links are not available for vaults: the server cannot decrypt their files (ADR 0010)"))
	}
	p := db.CreateLinkParams{FileID: f.ID, CreatedBy: id.UserID, MaxDownloads: m.GetMaxDownloads()}
	if p.MaxDownloads < 0 {
		return nil, invalid("max_downloads must be 0 (unlimited) or more")
	}
	if m.GetExpiresAt() != nil {
		at := m.GetExpiresAt().AsTime()
		if !at.After(time.Now()) {
			return nil, invalid("expires_at must be in the future")
		}
		p.ExpiresAt = pgtype.Timestamptz{Time: at, Valid: true}
	}
	if pw := m.GetPassword(); pw != "" {
		if len(pw) > maxPassword {
			return nil, invalid("password is too long")
		}
		h, err := auth.HashPassword(pw)
		if err != nil {
			return nil, err
		}
		p.PasswordHash = &h
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	p.TokenHash = HashToken(token)
	lid, err := s.q.CreateLink(ctx, p)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListLinks(ctx, db.ListLinksParams{CreatedBy: id.UserID, FileID: f.ID})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID == lid {
			return &v1.CreateLinkResponse{Link: linkProto(r), UrlPath: "/s/" + token}, nil
		}
	}
	return nil, errors.New("created link not found")
}

// ListLinks implements LinkService.ListLinks: the links the caller created, newest first.
func (s *Service) ListLinks(ctx context.Context, req *connect.Request[v1.ListLinksRequest]) (*connect.Response[v1.ListLinksResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	p := db.ListLinksParams{CreatedBy: id.UserID}
	if fid := req.Msg.GetFileId(); fid != "" && p.FileID.Scan(fid) != nil {
		return nil, namespaces.NotFound()
	}
	rows, err := s.q.ListLinks(ctx, p)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	out := &v1.ListLinksResponse{}
	for _, r := range rows {
		out.Links = append(out.Links, linkProto(r))
	}
	return connect.NewResponse(out), nil
}

// RevokeLink implements LinkService.RevokeLink. Only the link's creator can revoke it; revoking twice succeeds.
func (s *Service) RevokeLink(ctx context.Context, req *connect.Request[v1.RevokeLinkRequest]) (*connect.Response[v1.RevokeLinkResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	var lid pgtype.UUID
	if lid.Scan(req.Msg.GetLinkId()) != nil {
		return nil, namespaces.NotFound()
	}
	n, err := s.q.RevokeLink(ctx, db.RevokeLinkParams{ID: lid, CreatedBy: id.UserID})
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	if n == 0 {
		return nil, namespaces.NotFound()
	}
	return connect.NewResponse(&v1.RevokeLinkResponse{}), nil
}
