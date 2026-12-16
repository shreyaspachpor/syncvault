// Package keys implements KeyService for end-to-end encrypted vaults (ADR 0010). The server stores public keys
// and secrets that were wrapped on the client; it cannot open any of them and only checks their sizes.
package keys

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
	"github.com/shreyaspachpor/syncvault/server/internal/auth"
	"github.com/shreyaspachpor/syncvault/server/internal/db"
	"github.com/shreyaspachpor/syncvault/server/internal/files"
	"github.com/shreyaspachpor/syncvault/server/internal/namespaces"
	"github.com/shreyaspachpor/syncvault/server/internal/realtime"
)

const (
	keySize       = 32
	sealedKeySize = keySize + 48              // crypto_box_seal: ephemeral key (32) + tag (16) + payload
	wrappedSize   = crypto.Overhead + keySize // a private key sealed with XChaCha20-Poly1305
	maxKeysAtOnce = 50
	maxKDFMemKiB  = 1 << 20 // 1 GiB: keeps a hostile client from storing params that no browser could run
)

// Service implements syncvaultv1connect.KeyServiceHandler.
type Service struct {
	pool *pgxpool.Pool
	q    *db.Queries
	vk   *realtime.Valkey
	log  *slog.Logger
}

// NewService returns the KeyService handler.
func NewService(pool *pgxpool.Pool, vk *realtime.Valkey, log *slog.Logger) *Service {
	return &Service{pool: pool, q: db.New(pool), vk: vk, log: log}
}

func invalid(msg string) error { return connect.NewError(connect.CodeInvalidArgument, errors.New(msg)) }

func notSetUp(msg string) error {
	return files.ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_KEYS_NOT_SET_UP, msg)
}

func checkWrap(name string, enc, salt []byte, params string) error {
	if len(enc) != wrappedSize || len(salt) != crypto.SaltSize {
		return invalid(name + " has the wrong size")
	}
	var p crypto.KDFParams
	if json.Unmarshal([]byte(params), &p) != nil || p.Time < 1 || p.Time > 100 || p.MemoryKiB < 8 || p.MemoryKiB > maxKDFMemKiB {
		return invalid("kdf_params must be JSON like {\"t\":3,\"m_kib\":65536}")
	}
	return nil
}

// SetupKeys implements KeyService.SetupKeys.
func (s *Service) SetupKeys(ctx context.Context, req *connect.Request[v1.SetupKeysRequest]) (*connect.Response[v1.SetupKeysResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	switch {
	case len(m.GetPublicKey()) != keySize:
		err = invalid("public_key must be 32 bytes")
	case len(m.GetRecoveryEncryptedPrivateKey()) != wrappedSize:
		err = invalid("recovery_encrypted_private_key has the wrong size")
	default:
		err = checkWrap("encrypted_private_key", m.GetEncryptedPrivateKey(), m.GetKdfSalt(), m.GetKdfParams())
	}
	if err != nil {
		return nil, err
	}
	n, err := s.q.InsertUserKeys(ctx, db.InsertUserKeysParams{UserID: id.UserID, PublicKey: m.GetPublicKey(),
		EncryptedPrivateKey: m.GetEncryptedPrivateKey(), KdfSalt: m.GetKdfSalt(), KdfParams: []byte(m.GetKdfParams()),
		RecoveryEncryptedPrivateKey: m.GetRecoveryEncryptedPrivateKey()})
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	if n == 0 {
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("encryption keys are already set up"))
	}
	return connect.NewResponse(&v1.SetupKeysResponse{}), nil
}

// GetMyKeys implements KeyService.GetMyKeys.
func (s *Service) GetMyKeys(ctx context.Context, _ *connect.Request[v1.GetMyKeysRequest]) (*connect.Response[v1.GetMyKeysResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	k, err := s.q.GetUserKeys(ctx, id.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("encryption keys are not set up"))
	}
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.GetMyKeysResponse{PublicKey: k.PublicKey, EncryptedPrivateKey: k.EncryptedPrivateKey,
		KdfSalt: k.KdfSalt, KdfParams: k.KdfParams, RecoveryEncryptedPrivateKey: k.RecoveryEncryptedPrivateKey}), nil
}

// ChangePassphrase implements KeyService.ChangePassphrase.
func (s *Service) ChangePassphrase(ctx context.Context, req *connect.Request[v1.ChangePassphraseRequest]) (*connect.Response[v1.ChangePassphraseResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	if err := checkWrap("encrypted_private_key", m.GetEncryptedPrivateKey(), m.GetKdfSalt(), m.GetKdfParams()); err != nil {
		return nil, err
	}
	n, err := s.q.UpdatePassphraseWrap(ctx, db.UpdatePassphraseWrapParams{UserID: id.UserID,
		EncryptedPrivateKey: m.GetEncryptedPrivateKey(), KdfSalt: m.GetKdfSalt(), KdfParams: []byte(m.GetKdfParams())})
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	if n == 0 {
		return nil, notSetUp("set up encryption keys first")
	}
	return connect.NewResponse(&v1.ChangePassphraseResponse{}), nil
}

// GetPublicKey implements KeyService.GetPublicKey.
func (s *Service) GetPublicKey(ctx context.Context, req *connect.Request[v1.GetPublicKeyRequest]) (*connect.Response[v1.GetPublicKeyResponse], error) {
	if _, err := auth.Caller(ctx); err != nil {
		return nil, err
	}
	k, err := s.q.GetPublicKeyByEmail(ctx, req.Msg.GetEmail())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notSetUp("that person has not set up encryption yet; ask them to open Settings > Encryption")
	}
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.GetPublicKeyResponse{UserId: k.ID.String(), PublicKey: k.PublicKey}), nil
}

// CreateVault implements KeyService.CreateVault: an encrypted shared namespace owned by the caller, with its
// mount folder at the top of the caller's root, exactly where a shared folder's mount would be (ADR 0008).
func (s *Service) CreateVault(ctx context.Context, req *connect.Request[v1.CreateVaultRequest]) (*connect.Response[v1.CreateVaultResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	m := req.Msg
	res, err := files.Idempotent(ctx, s.q, s.log, id.UserID, m.GetIdempotencyKey(), syncvaultv1connect.KeyServiceCreateVaultProcedure,
		func() (*v1.CreateVaultResponse, error) { return s.createVault(ctx, id, m) })
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

func (s *Service) createVault(ctx context.Context, id auth.Identity, m *v1.CreateVaultRequest) (*v1.CreateVaultResponse, error) {
	name, err := files.CleanName(m.GetName())
	if err != nil {
		return nil, err
	}
	if len(m.GetWrappedKey()) != sealedKeySize {
		return nil, invalid("wrapped_key must be a sealed 32-byte vault key")
	}
	if ok, err := s.q.HasUserKeys(ctx, id.UserID); err != nil {
		return nil, err
	} else if !ok {
		return nil, notSetUp("set up encryption keys before creating a vault")
	}
	root, err := s.q.GetUserRoot(ctx, id.UserID)
	if err != nil {
		return nil, err
	}
	var ns pgtype.UUID
	var mount db.FileInfo
	var seq int64
	err = db.InTx(ctx, s.pool, func(q *db.Queries) error {
		if err := q.LockNamespaceTree(ctx, root); err != nil {
			return err
		}
		if ns, err = q.NewID(ctx); err != nil {
			return err
		}
		if err := q.CreateVaultNamespace(ctx, db.CreateVaultNamespaceParams{ID: ns, OwnerID: id.UserID}); err != nil {
			return err
		}
		mid, err := q.InsertMount(ctx, db.InsertMountParams{NamespaceID: root, Name: name, MountNamespaceID: ns})
		if errors.Is(err, pgx.ErrNoRows) {
			return files.NameTaken()
		}
		if err != nil {
			return err
		}
		if _, err := q.UpsertMember(ctx, db.UpsertMemberParams{NamespaceID: ns, UserID: id.UserID, Role: "owner", MountName: &name}); err != nil {
			return err
		}
		if err := q.UpsertNamespaceKey(ctx, db.UpsertNamespaceKeyParams{NamespaceID: ns, UserID: id.UserID, Epoch: 1, WrappedKey: m.GetWrappedKey()}); err != nil {
			return err
		}
		if seq, err = files.Changes(ctx, q, root, []pgtype.UUID{mid}, "create", 0, id.DeviceID); err != nil {
			return err
		}
		mount, err = q.GetFileInfo(ctx, mid)
		return err
	})
	if err != nil {
		return nil, err
	}
	files.Publish(ctx, s.log, s.vk, root, seq)
	if err := s.vk.PublishMemberships(ctx, id.UserID.String()); err != nil {
		s.log.WarnContext(ctx, "publish memberships failed", "err", err)
	}
	return &v1.CreateVaultResponse{NamespaceId: ns.String(), Folder: files.ToProto(mount)}, nil
}

// PutNamespaceKeys implements KeyService.PutNamespaceKeys (vault owner only).
func (s *Service) PutNamespaceKeys(ctx context.Context, req *connect.Request[v1.PutNamespaceKeysRequest]) (*connect.Response[v1.PutNamespaceKeysResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	err = s.putKeys(ctx, id, req.Msg)
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.PutNamespaceKeysResponse{}), nil
}

func (s *Service) putKeys(ctx context.Context, id auth.Identity, m *v1.PutNamespaceKeysRequest) error {
	a, err := namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId())
	if err != nil {
		return err
	}
	if a.Role != "owner" {
		return connect.NewError(connect.CodePermissionDenied, errors.New("only the vault's owner can share its key"))
	}
	ep, err := s.q.GetNamespaceEpoch(ctx, a.NamespaceID)
	if err != nil {
		return err
	}
	if !ep.Encrypted {
		return invalid("this folder is not a vault")
	}
	if len(m.GetKeys()) > maxKeysAtOnce {
		return invalid("too many keys in one call")
	}
	type put struct {
		user  pgtype.UUID
		epoch int32
		key   []byte
	}
	var puts []put
	for _, k := range m.GetKeys() {
		var u pgtype.UUID
		if u.Scan(k.GetUserId()) != nil || len(k.GetWrappedKey()) != sealedKeySize {
			return invalid("each key needs a user_id and a sealed 32-byte vault key")
		}
		if k.GetEpoch() < 1 || int64(k.GetEpoch()) > int64(ep.KeyEpoch) {
			return invalid("each key needs an epoch between 1 and the vault's current epoch")
		}
		if ok, err := s.q.HasUserKeys(ctx, u); err != nil {
			return err
		} else if !ok {
			return notSetUp("a recipient has not set up encryption yet")
		}
		puts = append(puts, put{u, int32(k.GetEpoch()), k.GetWrappedKey()}) //nolint:gosec // checked above
	}
	return db.InTx(ctx, s.pool, func(q *db.Queries) error {
		// Under the epoch lock, so a rotation cannot slip between the check and the insert (ADR 0012).
		cur, err := q.LockNamespaceEpoch(ctx, a.NamespaceID)
		if err != nil {
			return err
		}
		for _, p := range puts {
			if p.epoch > cur.KeyEpoch {
				return staleEpoch("the vault key changed; fetch it again")
			}
		}
		for _, p := range puts {
			if err := q.UpsertNamespaceKey(ctx, db.UpsertNamespaceKeyParams{NamespaceID: a.NamespaceID, UserID: p.user, Epoch: p.epoch, WrappedKey: p.key}); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetNamespaceKey implements KeyService.GetNamespaceKey.
func (s *Service) GetNamespaceKey(ctx context.Context, req *connect.Request[v1.GetNamespaceKeyRequest]) (*connect.Response[v1.GetNamespaceKeyResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	res, err := func() (*v1.GetNamespaceKeyResponse, error) {
		a, err := namespaces.Resolve(ctx, s.q, id.UserID, req.Msg.GetNamespaceId())
		if err != nil {
			return nil, err
		}
		ep, err := s.q.GetNamespaceEpoch(ctx, a.NamespaceID)
		if err != nil {
			return nil, err
		}
		if !ep.Encrypted {
			return &v1.GetNamespaceKeyResponse{}, nil
		}
		rows, err := s.q.ListMemberKeys(ctx, db.ListMemberKeysParams{NamespaceID: a.NamespaceID, UserID: id.UserID})
		if err != nil {
			return nil, err
		}
		out := &v1.GetNamespaceKeyResponse{Encrypted: true, KeyEpoch: uint32(ep.KeyEpoch), RotationRequired: ep.RotationRequired} //nolint:gosec // positive
		for _, r := range rows {
			out.Keys = append(out.Keys, &v1.NamespaceKey{Epoch: uint32(r.Epoch), WrappedKey: r.WrappedKey}) //nolint:gosec // positive
			if r.Epoch == ep.KeyEpoch {
				out.WrappedKey = r.WrappedKey
			}
		}
		if len(out.WrappedKey) == 0 { // no key for the current epoch: not usable
			return nil, namespaces.NotFound()
		}
		return out, nil
	}()
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}

// RotateNamespaceKey implements KeyService.RotateNamespaceKey (ADR 0012). The new key was generated and sealed
// by the caller's client; the server checks rights, the epoch and that every current member got a copy.
func (s *Service) RotateNamespaceKey(ctx context.Context, req *connect.Request[v1.RotateNamespaceKeyRequest]) (*connect.Response[v1.RotateNamespaceKeyResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.rotate(ctx, id, req.Msg); err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(&v1.RotateNamespaceKeyResponse{}), nil
}

func staleEpoch(msg string) error {
	return files.ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH, msg)
}

func (s *Service) rotate(ctx context.Context, id auth.Identity, m *v1.RotateNamespaceKeyRequest) error {
	a, err := namespaces.Resolve(ctx, s.q, id.UserID, m.GetNamespaceId())
	if err != nil {
		return err
	}
	if err := a.RequireWrite(); err != nil {
		return err
	}
	if m.GetNewEpoch() < 2 || m.GetNewEpoch() > 1<<30 {
		return invalid("new_epoch must be the current epoch plus one")
	}
	if len(m.GetKeys()) > maxKeysAtOnce {
		return invalid("too many keys in one call")
	}
	newEpoch := int32(m.GetNewEpoch()) //nolint:gosec // bounded above
	keys := map[pgtype.UUID][]byte{}
	for _, k := range m.GetKeys() {
		var u pgtype.UUID
		if u.Scan(k.GetUserId()) != nil || len(k.GetWrappedKey()) != sealedKeySize {
			return invalid("each key needs a user_id and a sealed 32-byte vault key")
		}
		if _, dup := keys[u]; dup {
			return invalid("a user appears twice")
		}
		keys[u] = k.GetWrappedKey()
	}
	return db.InTx(ctx, s.pool, func(q *db.Queries) error {
		ep, err := q.GetNamespaceEpoch(ctx, a.NamespaceID)
		if err != nil {
			return err
		}
		if !ep.Encrypted {
			return invalid("this folder is not a vault")
		}
		// The compare-and-set takes the row lock: commits that read the epoch (FOR SHARE) finish first or wait.
		if n, err := q.BumpNamespaceEpoch(ctx, db.BumpNamespaceEpochParams{ID: a.NamespaceID, NewEpoch: newEpoch}); err != nil {
			return err
		} else if n == 0 {
			return staleEpoch("the vault key was rotated by someone else; fetch the new key and retry")
		}
		members, err := q.ListVaultMembers(ctx, a.NamespaceID)
		if err != nil {
			return err
		}
		if len(members) != len(keys) {
			return precondition("seal the new key to every current member and to nobody else (a member was added or removed; list the members again)")
		}
		for _, mem := range members {
			key, ok := keys[mem.UserID]
			if !ok {
				return precondition("seal the new key to every current member and to nobody else (a member was added or removed; list the members again)")
			}
			if err := q.UpsertNamespaceKey(ctx, db.UpsertNamespaceKeyParams{NamespaceID: a.NamespaceID, UserID: mem.UserID, Epoch: newEpoch, WrappedKey: key}); err != nil {
				return err
			}
		}
		return nil
	})
}

func precondition(msg string) error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New(msg))
}

// ListVaultMembers implements KeyService.ListVaultMembers.
func (s *Service) ListVaultMembers(ctx context.Context, req *connect.Request[v1.ListVaultMembersRequest]) (*connect.Response[v1.ListVaultMembersResponse], error) {
	id, err := auth.Caller(ctx)
	if err != nil {
		return nil, err
	}
	res, err := func() (*v1.ListVaultMembersResponse, error) {
		a, err := namespaces.Resolve(ctx, s.q, id.UserID, req.Msg.GetNamespaceId())
		if err != nil {
			return nil, err
		}
		ep, err := s.q.GetNamespaceEpoch(ctx, a.NamespaceID)
		if err != nil {
			return nil, err
		}
		if !ep.Encrypted {
			return nil, invalid("this folder is not a vault")
		}
		rows, err := s.q.ListVaultMembers(ctx, a.NamespaceID)
		if err != nil {
			return nil, err
		}
		out := &v1.ListVaultMembersResponse{KeyEpoch: uint32(ep.KeyEpoch), RotationRequired: ep.RotationRequired} //nolint:gosec // positive
		for _, r := range rows {
			out.Members = append(out.Members, &v1.VaultMember{UserId: r.UserID.String(), Role: r.Role, PublicKey: r.PublicKey})
		}
		return out, nil
	}()
	if err != nil {
		return nil, files.Fail(ctx, s.log, err)
	}
	return connect.NewResponse(res), nil
}
