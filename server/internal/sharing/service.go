// Package sharing implements ShareService. Sharing a folder moves its subtree into a new "shared" namespace in one
// transaction; the folder's own row stays where it was as the owner's mount, and each member gets a mount at the
// top of their root (spec "Sharing", ADR 0008).
package sharing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
	"github.com/shreyaspachpor/syncvault/server/internal/storage"
)

const (
	// maxMountTries bounds the counter added to a member's mount name when "Photos (from Asha)" is taken too.
	maxMountTries = 20
	// maxInvites bounds one ShareFolder call.
	maxInvites = 50
)

// Service implements syncvaultv1connect.ShareServiceHandler.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	blob storage.Blob
	vk   *realtime.Valkey
	log  *slog.Logger
}

// NewService returns the ShareService handler.
func NewService(pool *pgxpool.Pool, blob storage.Blob, vk *realtime.Valkey, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), blob: blob, vk: vk, log: log}
}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }

func precondition(msg string) error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
}

func ownerOnly() error {
	return connect.NewError(connect.CodePermissionDenied, errors.New("only the folder's owner can do this"))
}

func validRole(r string) bool { return r == "editor" || r == "viewer" }

// changes collects the highest new seq per namespace, published after the commit.
type changes map[pgtype.UUID]int64

func (c changes) add(ctx context.Context, q *db.Queries, ns pgtype.UUID, ids []pgtype.UUID, action string, device pgtype.UUID) error {
	seq, err := files.Changes(ctx, q, ns, ids, action, 0, device)
	if seq > c[ns] {
		c[ns] = seq
	}
	return err
}

func (s *Service) publish(ctx context.Context, c changes) {
	for ns, seq := range c {
		files.Publish(ctx, s.log, s.vk, ns, seq)
	}
}

// membershipsChanged tells the users' open WatchChanges streams, on every instance, to re-read their
// namespaces. A failure only delays them until they reconnect, so it is logged.
func (s *Service) membershipsChanged(ctx context.Context, users ...pgtype.UUID) {
	for _, u := range users {
		if err := s.vk.PublishMemberships(ctx, u.String()); err != nil {
			s.log.WarnContext(ctx, "publish memberships failed", "err", err)
		}
	}
}

type invitee struct {
	id, root pgtype.UUID
	role     string
}

// invitees resolves and validates the invites; every email must belong to an account other than the caller's.
func (s *Service) invitees(ctx context.Context, caller pgtype.UUID, in []*v1.Invite) ([]invitee, error) {
	if len(in) > maxInvites {
		return nil, invalid(fmt.Sprintf("at most %d invites at a time", maxInvites))
	}
	var out []invitee
	seen := map[pgtype.UUID]bool{}
	for _, inv := range in {
		if !validRole(inv.GetRole()) {
			return nil, invalid("role must be editor or viewer")
		}
		email := strings.TrimSpace(inv.GetEmail())
		u, err := s.q.GetUserByEmailForShare(ctx, email)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no SyncVault account uses %q", email))
		}
		if err != nil {
			return nil, err
		}
		if u.ID == caller {
			return nil, invalid("you cannot invite yourself")
		}
		if seen[u.ID] {
			continue
		}
		seen[u.ID] = true
		out = append(out, invitee{id: u.ID, root: u.RootNamespaceID, role: inv.GetRole()})
	}
	return out, nil
}

// ShareFolder implements ShareService.ShareFolder.
func (s *Service) ShareFolder(ctx context.Context, req *connect.Request[v1.ShareFolderRequest]) (*connect.Response[v1.ShareFolderResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := files.Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.ShareServiceShareFolderProcedure,
		func() (*v1.ShareFolderResponse, error) { return s.share(ctx, id, m) })
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) share(ctx context.Context, id auth.Identity, m *v1.ShareFolderRequest) (*v1.ShareFolderResponse, error) {
	f, a, err := files.Load(ctx, s.q, id.UserID, m.GetFolderId())
	if err != nil {
		return nil, err
	}
	if !f.IsDir {
		return nil, invalid("only folders can be shared; use a public link for a single file")
	}
	invites, err := s.invitees(ctx, id.UserID, m.GetInvites())
	if err != nil {
		return nil, err
	}
	me, err := s.q.GetUser(ctx, id.UserID)
	if err != nil {
		return nil, err
	}
	c := changes{}
	var ns pgtype.UUID
	if f.MountNamespaceID.Valid { // already shared: invite more members
		ns = f.MountNamespaceID
		ma, err := namespaces.Of(ctx, s.q, id.UserID, ns)
		if err != nil {
			return nil, err
		}
		if ma.Role != "owner" {
			return nil, ownerOnly()
		}
		err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
			if err := files.LockTrees(ctx, q, roots(invites)...); err != nil {
				return err
			}
			if err := requireVaultKeys(ctx, q, ns, invites); err != nil {
				return err
			}
			return s.addMembers(ctx, q, c, ns, f.Name, me.DisplayName, invites, id.DeviceID)
		})
		if err != nil {
			return nil, err
		}
	} else {
		if f.NamespaceID != me.RootNamespaceID {
			info, err := s.q.GetNamespace(ctx, f.NamespaceID)
			if err != nil {
				return nil, err
			}
			if info.Kind == "shared" {
				return nil, precondition("folders inside a shared folder cannot be shared on their own; share the shared folder itself")
			}
			return nil, ownerOnly()
		}
		if a.Role != "owner" {
			return nil, ownerOnly()
		}
		if ns, err = s.convert(ctx, c, id, f, me.DisplayName, invites); err != nil {
			return nil, err
		}
	}
	s.publish(ctx, c)
	s.membershipsChanged(ctx, append(users(invites), id.UserID)...)
	members, err := s.members(ctx, ns)
	if err != nil {
		return nil, err
	}
	return &v1.ShareFolderResponse{NamespaceId: ns.String(), Members: members}, nil
}

func users(in []invitee) []pgtype.UUID {
	out := make([]pgtype.UUID, len(in))
	for i, v := range in {
		out[i] = v.id
	}
	return out
}

func roots(in []invitee) []pgtype.UUID {
	out := make([]pgtype.UUID, len(in))
	for i, v := range in {
		out[i] = v.root
	}
	return out
}

// convert turns folder f of the caller's root into a new shared namespace and adds the invitees. Chunk objects are
// copied to the new namespace's keys before the transaction (the slow part, without holding the tree lock); the
// transaction re-reads the chunk list under the lock and copies any chunk committed in between.
func (s *Service) convert(ctx context.Context, c changes, id auth.Identity, f db.FileInfo, owner string, invites []invitee) (pgtype.UUID, error) {
	root := f.NamespaceID
	ns, err := s.q.NewID(ctx)
	if err != nil {
		return ns, err
	}
	copied := map[string]bool{}
	pre, err := s.q.SubtreeChunks(ctx, db.SubtreeChunksParams{Folder: f.ID, NamespaceID: root})
	if err != nil {
		return ns, err
	}
	if err := s.copyChunks(ctx, ns, pre, copied); err != nil {
		return ns, err
	}
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		if err := files.LockTrees(ctx, q, append(roots(invites), root)...); err != nil {
			return err
		}
		cur, err := q.GetFileInfo(ctx, f.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return namespaces.NotFound()
		}
		if err != nil {
			return err
		}
		if cur.NamespaceID != root || cur.MountNamespaceID.Valid {
			return precondition("the folder changed while it was being shared; try again")
		}
		if has, err := q.SubtreeHasMount(ctx, f.ID); err != nil {
			return err
		} else if has {
			return precondition("the folder contains a shared folder; move that out first")
		}
		chunks, err := q.SubtreeChunks(ctx, db.SubtreeChunksParams{Folder: f.ID, NamespaceID: root})
		if err != nil {
			return err
		}
		if err := s.copyChunks(ctx, ns, chunks, copied); err != nil {
			return err
		}
		if err := q.CreateSharedNamespace(ctx, db.CreateSharedNamespaceParams{ID: ns, OwnerID: id.UserID}); err != nil {
			return err
		}
		in := db.InsertMovedChunksParams{NamespaceID: ns}
		for _, ch := range chunks {
			in.Hashes = append(in.Hashes, ch.Hash)
			in.Sizes = append(in.Sizes, ch.Size)
			in.StoredSizes = append(in.StoredSizes, ch.StoredSize)
			in.Encodings = append(in.Encodings, ch.Encoding)
			in.Refs = append(in.Refs, ch.N)
		}
		bytes, err := q.InsertMovedChunks(ctx, in)
		if err != nil {
			return err
		}
		if err := q.ReleaseChunkRefs(ctx, db.ReleaseChunkRefsParams{NamespaceID: root, Hashes: in.Hashes, Refs: in.Refs}); err != nil {
			return err
		}
		// Not checked against the quota: sharing must not fail on it. The released copies in the root are
		// counted until chunk GC (CP9) deletes them, as after any delete.
		if _, err := q.AddUsedBytes(ctx, db.AddUsedBytesParams{NamespaceID: ns, Bytes: bytes}); err != nil {
			return err
		}
		moved, err := q.MoveSubtreeToNamespace(ctx, db.MoveSubtreeToNamespaceParams{NamespaceID: ns, Folder: f.ID})
		if err != nil {
			return err
		}
		if err := q.SetMount(ctx, db.SetMountParams{ID: f.ID, NamespaceID: ns}); err != nil {
			return err
		}
		name := f.Name
		if _, err := q.UpsertMember(ctx, db.UpsertMemberParams{NamespaceID: ns, UserID: id.UserID, Role: "owner", MountParentID: f.ParentID, MountName: &name}); err != nil {
			return err
		}
		var live []pgtype.UUID
		for _, r := range moved {
			if r.Live {
				live = append(live, r.ID)
			}
		}
		// The root loses the subtree and its folder becomes a mount; the new namespace starts with the subtree.
		if err := c.add(ctx, q, root, live, "delete", id.DeviceID); err != nil {
			return err
		}
		if err := c.add(ctx, q, root, []pgtype.UUID{f.ID}, "move", id.DeviceID); err != nil {
			return err
		}
		if err := c.add(ctx, q, ns, live, "create", id.DeviceID); err != nil {
			return err
		}
		return s.addMembers(ctx, q, c, ns, f.Name, owner, invites, id.DeviceID)
	})
	return ns, err
}

// copyChunks copies the chunks not copied yet to the new namespace's keys.
func (s *Service) copyChunks(ctx context.Context, ns pgtype.UUID, chunks []db.SubtreeChunksRow, copied map[string]bool) error {
	var from, to []string
	for _, ch := range chunks {
		if !copied[ch.Hash] {
			from, to = append(from, ch.StorageKey), append(to, storage.Key(ns.String(), ch.Hash))
		}
	}
	if err := storage.CopyAll(ctx, s.blob, from, to); err != nil {
		return err
	}
	for _, ch := range chunks {
		copied[ch.Hash] = true
	}
	return nil
}

// addMembers adds or updates each invitee; new members get a mount at the top of their root. The caller holds
// the invitees' root tree locks.
func (s *Service) addMembers(ctx context.Context, q *db.Queries, c changes, ns pgtype.UUID, name, owner string, invites []invitee, device pgtype.UUID) error {
	for _, inv := range invites {
		inserted, err := q.UpsertMember(ctx, db.UpsertMemberParams{NamespaceID: ns, UserID: inv.id, Role: inv.role})
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("the owner is already a member")
		}
		if err != nil {
			return err
		}
		if !inserted {
			continue // an existing member: only the role changed
		}
		mount, mountName, err := insertMount(ctx, q, inv.root, ns, name, owner)
		if err != nil {
			return err
		}
		if err := q.SetMountName(ctx, db.SetMountNameParams{NamespaceID: ns, UserID: inv.id, MountName: &mountName}); err != nil {
			return err
		}
		if err := c.add(ctx, q, inv.root, []pgtype.UUID{mount}, "create", device); err != nil {
			return err
		}
	}
	return nil
}

// insertMount creates a member's mount named after the folder; a clash adds " (from Owner)" and then a counter.
func insertMount(ctx context.Context, q *db.Queries, root, ns pgtype.UUID, name, owner string) (pgtype.UUID, string, error) {
	for n := 0; n <= maxMountTries; n++ {
		cand := name
		switch {
		case n == 1:
			cand = fmt.Sprintf("%s (from %s)", name, owner)
		case n > 1:
			cand = fmt.Sprintf("%s (from %s) %d", name, owner, n)
		}
		if n > 0 {
			var err error
			if cand, err = files.CleanName(cand); err != nil {
				return pgtype.UUID{}, "", err
			}
		}
		id, err := q.InsertMount(ctx, db.InsertMountParams{NamespaceID: root, Name: cand, MountNamespaceID: ns})
		if !errors.Is(err, pgx.ErrNoRows) {
			return id, cand, err
		}
	}
	return pgtype.UUID{}, "", files.NameTaken()
}

func memberProto(userID pgtype.UUID, email, name, role string, at pgtype.Timestamptz) *v1.Member {
	return &v1.Member{UserId: userID.String(), Email: email, DisplayName: name, Role: role, AddedAt: timestamppb.New(at.Time)}
}

func (s *Service) members(ctx context.Context, ns pgtype.UUID) ([]*v1.Member, error) {
	rows, err := s.q.ListMembers(ctx, ns)
	if err != nil {
		return nil, err
	}
	out := make([]*v1.Member, len(rows))
	for i, r := range rows {
		out[i] = memberProto(r.UserID, r.Email, r.DisplayName, r.Role, r.CreatedAt)
	}
	return out, nil
}

// sharedAccess resolves the caller's membership in a shared namespace; root namespaces are not shares.
func (s *Service) sharedAccess(ctx context.Context, user pgtype.UUID, nsID string) (namespaces.Access, error) {
	if nsID == "" {
		return namespaces.Access{}, namespaces.NotFound()
	}
	a, err := namespaces.Resolve(ctx, s.q, user, nsID)
	if err != nil {
		return a, err
	}
	info, err := s.q.GetNamespace(ctx, a.NamespaceID)
	if err != nil {
		return a, err
	}
	if info.Kind != "shared" {
		return a, namespaces.NotFound()
	}
	return a, nil
}

// ListMembers implements ShareService.ListMembers: any member may see who else is in the folder.
func (s *Service) ListMembers(ctx context.Context, req *connect.Request[v1.ListMembersRequest]) (*connect.Response[v1.ListMembersResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.sharedAccess(ctx, id.UserID, req.Msg.GetNamespaceId())
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	members, err := s.members(ctx, a.NamespaceID)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.ListMembersResponse{Members: members}), nil
}

// target resolves an owner-only call on another member of a shared namespace.
func (s *Service) target(ctx context.Context, caller pgtype.UUID, nsID, userID string) (namespaces.Access, pgtype.UUID, error) {
	a, err := s.sharedAccess(ctx, caller, nsID)
	if err != nil {
		return a, pgtype.UUID{}, err
	}
	if a.Role != "owner" {
		return a, pgtype.UUID{}, ownerOnly()
	}
	var uid pgtype.UUID
	if uid.Scan(userID) != nil {
		return a, uid, namespaces.NotFound()
	}
	if uid == caller {
		return a, uid, precondition("the owner's own membership cannot be changed")
	}
	return a, uid, nil
}

// UpdateMemberRole implements ShareService.UpdateMemberRole (owner only).
func (s *Service) UpdateMemberRole(ctx context.Context, req *connect.Request[v1.UpdateMemberRoleRequest]) (*connect.Response[v1.UpdateMemberRoleResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := func() (*v1.UpdateMemberRoleResponse, error) {
		if !validRole(m.GetRole()) {
			return nil, invalid("role must be editor or viewer")
		}
		a, uid, err := s.target(ctx, id.UserID, m.GetNamespaceId(), m.GetUserId())
		if err != nil {
			return nil, err
		}
		if _, err := s.q.GetMember(ctx, db.GetMemberParams{NamespaceID: a.NamespaceID, UserID: uid}); errors.Is(err, pgx.ErrNoRows) {
			return nil, namespaces.NotFound()
		} else if err != nil {
			return nil, err
		}
		if err := s.q.SetMemberRole(ctx, db.SetMemberRoleParams{Role: m.GetRole(), NamespaceID: a.NamespaceID, UserID: uid}); err != nil {
			return nil, err
		}
		r, err := s.q.GetMember(ctx, db.GetMemberParams{NamespaceID: a.NamespaceID, UserID: uid})
		if err != nil {
			return nil, err
		}
		return &v1.UpdateMemberRoleResponse{Member: memberProto(r.UserID, r.Email, r.DisplayName, r.Role, r.CreatedAt)}, nil
	}()
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

// RemoveMember implements ShareService.RemoveMember (owner only).
func (s *Service) RemoveMember(ctx context.Context, req *connect.Request[v1.RemoveMemberRequest]) (*connect.Response[v1.RemoveMemberResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, uid, err := s.target(ctx, id.UserID, req.Msg.GetNamespaceId(), req.Msg.GetUserId())
	if err == nil {
		err = s.remove(ctx, a.NamespaceID, uid, id.DeviceID)
	}
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.RemoveMemberResponse{}), nil
}

// LeaveShare implements ShareService.LeaveShare: a member removes themselves; the owner cannot leave.
func (s *Service) LeaveShare(ctx context.Context, req *connect.Request[v1.LeaveShareRequest]) (*connect.Response[v1.LeaveShareResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	a, err := s.sharedAccess(ctx, id.UserID, req.Msg.GetNamespaceId())
	switch {
	case err != nil:
	case a.Role == "owner":
		err = precondition("the owner cannot leave their own shared folder")
	default:
		err = s.remove(ctx, a.NamespaceID, id.UserID, id.DeviceID)
	}
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.LeaveShareResponse{}), nil
}

// remove deletes a non-owner membership and the member's mount; their devices see a delete on the next sync.
func (s *Service) remove(ctx context.Context, ns, user, device pgtype.UUID) error {
	root, err := s.q.GetUserRoot(ctx, user)
	if err != nil {
		return err
	}
	c := changes{}
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		if err := q.LockNamespaceTree(ctx, root); err != nil {
			return err
		}
		n, err := q.DeleteMember(ctx, db.DeleteMemberParams{NamespaceID: ns, UserID: user})
		if err != nil {
			return err
		}
		if n == 0 {
			return namespaces.NotFound()
		}
		if err := q.DeleteNamespaceKey(ctx, db.DeleteNamespaceKeyParams{NamespaceID: ns, UserID: user}); err != nil { // no more key for them; see ADR 0010 on revocation
			return err
		}
		// Owes a rotation: uploads to a vault are refused until a member's client rotates its key (ADR 0012).
		if err := q.MarkRotationRequired(ctx, ns); err != nil {
			return err
		}
		mounts, err := q.DeleteMounts(ctx, db.DeleteMountsParams{RootNamespaceID: root, MountNamespaceID: ns})
		if err != nil {
			return err
		}
		return c.add(ctx, q, root, mounts, "delete", device)
	})
	if err == nil {
		s.publish(ctx, c)
		s.membershipsChanged(ctx, user)
	}
	return err
}

// ListSharedWithMe implements ShareService.ListSharedWithMe. Shares the caller owns are included with role
// "owner", so clients can map every mount id to its namespace.
func (s *Service) ListSharedWithMe(ctx context.Context, _ *connect.Request[v1.ListSharedWithMeRequest]) (*connect.Response[v1.ListSharedWithMeResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListSharedWithMe(ctx, id.UserID)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	out := &v1.ListSharedWithMeResponse{}
	for _, r := range rows {
		out.Folders = append(out.Folders, &v1.SharedFolder{
			NamespaceId: r.NamespaceID.String(), MountName: r.MountName, MountId: r.MountID,
			OwnerDisplayName: r.OwnerDisplayName, Role: r.Role, Encrypted: r.Encrypted,
		})
	}
	return connect.NewResponse(out), nil
}

// requireVaultKeys makes sure every invitee to an encrypted namespace already has the vault key sealed to them at
// the current epoch (KeyService.PutNamespaceKeys), because the server can never seal it itself. The epoch is read
// under FOR SHARE, the lock RotateNamespaceKey needs exclusively: either this invite commits first and the
// rotation then has to seal to the new member too, or the rotation commits first and this fails with
// STALE_KEY_EPOCH so the inviting client seals the new key and retries (ADR 0012).
func requireVaultKeys(ctx context.Context, q *db.Queries, ns pgtype.UUID, invites []invitee) error {
	if enc, err := q.IsNamespaceEncrypted(ctx, ns); err != nil || !enc {
		return err
	}
	if _, err := q.LockNamespaceEpoch(ctx, ns); err != nil {
		return err
	}
	for _, inv := range invites {
		if ok, err := q.HasNamespaceKey(ctx, db.HasNamespaceKeyParams{NamespaceID: ns, UserID: inv.id}); err != nil {
			return err
		} else if ok {
			continue
		}
		if old, err := q.ListMemberKeys(ctx, db.ListMemberKeysParams{NamespaceID: ns, UserID: inv.id}); err != nil {
			return err
		} else if len(old) > 0 { // keys for older epochs only: the vault was rotated since they were sealed
			return files.ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH,
				"the vault key was rotated; seal the new key to every invitee and invite again")
		}
		return files.ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_KEYS_NOT_SET_UP,
			"seal the vault key to every invitee first (they need encryption set up)")
	}
	return nil
}
