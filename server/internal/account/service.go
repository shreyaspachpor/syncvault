// Package account implements AccountService: usage and quota, profile, and account deletion.
package account

import (
	"context"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

// Service implements syncvaultv1connect.AccountServiceHandler.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	auth *auth.Service
	vk   *realtime.Valkey
	log  *slog.Logger
}

// NewService returns the AccountService handler; authSvc confirms the user before DeleteAccount.
func NewService(pool *pgxpool.Pool, authSvc *auth.Service, vk *realtime.Valkey, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), auth: authSvc, vk: vk, log: log}
}

// GetUsage implements AccountService.GetUsage.
func (s *Service) GetUsage(ctx context.Context, _ *connect.Request[v1.GetUsageRequest]) (*connect.Response[v1.GetUsageResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	u, err := s.q.GetUsage(ctx, id.UserID)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.GetUsageResponse{
		UsedBytes: u.UsedBytes, QuotaBytes: u.QuotaBytes, LogicalBytes: u.LogicalBytes, UniqueBytes: u.UniqueBytes,
	}), nil
}

// UpdateProfile implements AccountService.UpdateProfile.
func (s *Service) UpdateProfile(ctx context.Context, req *connect.Request[v1.UpdateProfileRequest]) (*connect.Response[v1.UpdateProfileResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	name, err := auth.CleanName(req.Msg.GetDisplayName(), "display_name")
	if err != nil {
		return nil, err
	}
	if err := s.q.SetDisplayName(ctx, db.SetDisplayNameParams{DisplayName: name, ID: id.UserID}); err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.UpdateProfileResponse{DisplayName: name}), nil
}

// DeleteAccount implements AccountService.DeleteAccount. Everything the user owns goes in one transaction:
// their namespaces (shared ones included, so members' mounts of them disappear), devices, sessions, passkeys and
// links. Chunk objects are left for orphan cleanup (CP9).
func (s *Service) DeleteAccount(ctx context.Context, req *connect.Request[v1.DeleteAccountRequest]) (*connect.Response[v1.DeleteAccountResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	if err := s.auth.Reauthenticate(ctx, id.UserID, m.GetPassword(), m.GetPasskeyChallengeId(), m.GetPasskeyCredentialJson()); err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	seqs := map[pgtype.UUID]int64{}
	var devices, members []pgtype.UUID
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		mounts, err := q.ForeignMountsOf(ctx, id.UserID)
		if err != nil {
			return err
		}
		byNS := map[pgtype.UUID][]pgtype.UUID{}
		var nss []pgtype.UUID
		for _, r := range mounts {
			if _, ok := byNS[r.NamespaceID]; !ok {
				nss = append(nss, r.NamespaceID)
			}
			byNS[r.NamespaceID] = append(byNS[r.NamespaceID], r.ID)
		}
		if err := files.LockTrees(ctx, q, nss...); err != nil {
			return err
		}
		// Members' mounts are deleted by the cascade below; their devices learn of it from these rows.
		for ns, ids := range byNS {
			if seqs[ns], err = files.Changes(ctx, q, ns, ids, "delete", 0, pgtype.UUID{}); err != nil {
				return err
			}
		}
		if devices, err = q.ListUserDevices(ctx, id.UserID); err != nil {
			return err
		}
		if members, err = q.MembersOfOwnedShares(ctx, id.UserID); err != nil {
			return err
		}
		// Vaults the user belonged to owe a rotation: the departed account held their keys (ADR 0012).
		if err := q.MarkRotationRequiredForUser(ctx, id.UserID); err != nil {
			return err
		}
		if err := q.ClearRootNamespace(ctx, id.UserID); err != nil {
			return err
		}
		if err := q.DeleteUserNamespaces(ctx, id.UserID); err != nil {
			return err
		}
		return q.DeleteUser(ctx, id.UserID)
	})
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	for ns, seq := range seqs {
		files.Publish(ctx, s.log, s.vk, ns, seq)
	}
	for _, u := range members { // their streams stop watching the deleted shares
		if err := s.vk.PublishMemberships(ctx, u.String()); err != nil {
			s.log.WarnContext(ctx, "publish memberships failed", "err", err)
		}
	}
	for _, d := range devices { // closes the user's open WatchChanges streams
		if err := s.vk.PublishRevoked(ctx, d.String()); err != nil {
			s.log.WarnContext(ctx, "publish revoked failed", "err", err)
		}
	}
	return connect.NewResponse(&v1.DeleteAccountResponse{}), nil
}
