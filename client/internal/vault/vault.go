// Package vault is the desktop client's end-to-end encryption: key setup with a passphrase and a recovery key,
// unlocking the private key on this computer, and opening and sharing vault keys. All cryptography is in
// pkg/crypto; the server only ever sees wrapped secrets (ADR 0010).
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	"github.com/shreyaspachpor/syncvault/client/syncengine"
	"github.com/shreyaspachpor/syncvault/pkg/apierr"
	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// ErrLocked means the private key is not unlocked on this computer: run `syncvault keys unlock`.
var ErrLocked = errors.New("encryption keys are locked: run `syncvault keys unlock`")

// Server is the part of the API the manager uses; *api.Client implements it.
type Server interface {
	SetupKeys(ctx context.Context, m *v1.SetupKeysRequest) error
	GetMyKeys(ctx context.Context) (*v1.GetMyKeysResponse, error)
	ChangePassphrase(ctx context.Context, m *v1.ChangePassphraseRequest) error
	GetPublicKey(ctx context.Context, email string) (*v1.GetPublicKeyResponse, error)
	CreateVault(ctx context.Context, name string, wrappedKey []byte) (*v1.CreateVaultResponse, error)
	PutNamespaceKeys(ctx context.Context, ns string, keys []*v1.NamespaceKey) error
	GetNamespaceKey(ctx context.Context, ns string) (*v1.GetNamespaceKeyResponse, error)
	RotateNamespaceKey(ctx context.Context, ns string, newEpoch uint32, keys []*v1.NamespaceKey) error
	ListVaultMembers(ctx context.Context, ns string) (*v1.ListVaultMembersResponse, error)
	ListMembers(ctx context.Context, ns string) ([]*v1.Member, error)
	RemoveMember(ctx context.Context, ns, userID string) error
}

// Store keeps the unlocked private key between runs (the OS keychain in the client).
type Store interface {
	Load() (crypto.Key, error) // ErrLocked when nothing is stored
	Save(crypto.Key) error
	Delete() error
}

// Manager holds a user's keys on one computer.
type Manager struct {
	Server Server
	Store  Store
	// KDF is the Argon2id cost for new passphrases; the zero value means crypto.DefaultKDFParams.
	KDF crypto.KDFParams
}

func (m *Manager) kdf() crypto.KDFParams {
	if m.KDF == (crypto.KDFParams{}) {
		return crypto.DefaultKDFParams
	}
	return m.KDF
}

// wrapWith derives a wrapping key from passphrase and seals priv under it.
func (m *Manager) wrapWith(passphrase string, priv crypto.Key) (enc, salt []byte, params string, err error) {
	if salt, err = crypto.NewSalt(); err != nil {
		return
	}
	p := m.kdf()
	wk, err := crypto.DeriveKey([]byte(passphrase), salt, p)
	if err != nil {
		return
	}
	if enc, err = crypto.WrapPrivateKey(wk, priv); err != nil {
		return
	}
	b, _ := json.Marshal(p)
	return enc, salt, string(b), nil
}

// Setup creates the user's key pair, stores it wrapped under the passphrase and under a new recovery key, and
// leaves the private key unlocked on this computer. It returns the recovery key, which is shown once and never
// stored anywhere else: without it and the passphrase, vault data cannot be recovered.
func (m *Manager) Setup(ctx context.Context, passphrase string) (recovery string, err error) {
	if len(passphrase) < 8 {
		return "", errors.New("the passphrase must be at least 8 characters")
	}
	kp, err := crypto.GenerateKeyPair()
	if err != nil {
		return "", err
	}
	enc, salt, params, err := m.wrapWith(passphrase, kp.Private)
	if err != nil {
		return "", err
	}
	rk, printed, err := crypto.NewRecoveryKey()
	if err != nil {
		return "", err
	}
	rec, err := crypto.WrapPrivateKey(rk, kp.Private)
	if err != nil {
		return "", err
	}
	if err := m.Server.SetupKeys(ctx, &v1.SetupKeysRequest{PublicKey: kp.Public[:], EncryptedPrivateKey: enc, KdfSalt: salt,
		KdfParams: params, RecoveryEncryptedPrivateKey: rec}); err != nil {
		return "", err
	}
	return printed, m.Store.Save(kp.Private)
}

// Unlock opens the private key with the passphrase, or with the recovery key when secret parses as one, and
// remembers it on this computer.
func (m *Manager) Unlock(ctx context.Context, secret string) error {
	priv, _, err := m.open(ctx, secret)
	if err != nil {
		return err
	}
	return m.Store.Save(priv)
}

func (m *Manager) open(ctx context.Context, secret string) (crypto.Key, *v1.GetMyKeysResponse, error) {
	var none crypto.Key
	keys, err := m.Server.GetMyKeys(ctx)
	if err != nil {
		return none, nil, err
	}
	if rk, err := crypto.ParseRecoveryKey(secret); err == nil {
		priv, err := crypto.UnwrapPrivateKey(rk, keys.GetRecoveryEncryptedPrivateKey())
		return priv, keys, err
	}
	var p crypto.KDFParams
	if err := json.Unmarshal([]byte(keys.GetKdfParams()), &p); err != nil {
		return none, nil, fmt.Errorf("stored key parameters: %w", err)
	}
	wk, err := crypto.DeriveKey([]byte(secret), keys.GetKdfSalt(), p)
	if err != nil {
		return none, nil, err
	}
	priv, err := crypto.UnwrapPrivateKey(wk, keys.GetEncryptedPrivateKey())
	if err != nil {
		return none, nil, errors.New("wrong passphrase or recovery key")
	}
	return priv, keys, nil
}

// Lock forgets the private key on this computer.
func (m *Manager) Lock() error { return m.Store.Delete() }

// ChangePassphrase re-wraps the unlocked private key under a new passphrase (the way back in after using the
// recovery key).
func (m *Manager) ChangePassphrase(ctx context.Context, passphrase string) error {
	if len(passphrase) < 8 {
		return errors.New("the passphrase must be at least 8 characters")
	}
	priv, err := m.Store.Load()
	if err != nil {
		return err
	}
	enc, salt, params, err := m.wrapWith(passphrase, priv)
	if err != nil {
		return err
	}
	return m.Server.ChangePassphrase(ctx, &v1.ChangePassphraseRequest{EncryptedPrivateKey: enc, KdfSalt: salt, KdfParams: params})
}

// keyPair returns the unlocked key pair.
func (m *Manager) keyPair(ctx context.Context) (crypto.KeyPair, error) {
	priv, err := m.Store.Load()
	if err != nil {
		return crypto.KeyPair{}, err
	}
	keys, err := m.Server.GetMyKeys(ctx)
	if err != nil {
		return crypto.KeyPair{}, err
	}
	var pub crypto.Key
	if copy(pub[:], keys.GetPublicKey()) != len(pub) {
		return crypto.KeyPair{}, errors.New("the server returned a malformed public key")
	}
	return crypto.KeyPair{Public: pub, Private: priv}, nil
}

// VaultKeys returns every epoch's key of vault namespace ns that the caller holds. It implements
// syncengine.VaultKeys.
func (m *Manager) VaultKeys(ctx context.Context, ns string) (syncengine.VaultKeyset, error) {
	kp, err := m.keyPair(ctx)
	if err != nil {
		return syncengine.VaultKeyset{}, err
	}
	res, err := m.Server.GetNamespaceKey(ctx, ns)
	if err != nil {
		return syncengine.VaultKeyset{}, err
	}
	if !res.GetEncrypted() {
		return syncengine.VaultKeyset{}, errors.New("not a vault")
	}
	set := syncengine.VaultKeyset{Epoch: res.GetKeyEpoch(), Keys: map[uint32]crypto.Key{}, RotationRequired: res.GetRotationRequired()}
	for _, k := range res.GetKeys() {
		key, err := crypto.OpenVaultKey(kp, k.GetWrappedKey())
		if err != nil {
			return set, fmt.Errorf("vault key for epoch %d: %w", k.GetEpoch(), err)
		}
		set.Keys[k.GetEpoch()] = key
	}
	if _, ok := set.Keys[set.Epoch]; !ok {
		return set, errors.New("the server returned no key for the current epoch")
	}
	return set, nil
}

// CreateVault makes a new vault with a fresh key, sealed to the user's own public key. It returns the vault's
// namespace ID and the ID of its folder in the user's root.
func (m *Manager) CreateVault(ctx context.Context, name string) (namespaceID, folderID string, err error) {
	kp, err := m.keyPair(ctx)
	if err != nil {
		return "", "", err
	}
	vk, err := crypto.NewVaultKey()
	if err != nil {
		return "", "", err
	}
	sealed, err := crypto.SealVaultKey(kp.Public, vk)
	if err != nil {
		return "", "", err
	}
	res, err := m.Server.CreateVault(ctx, name, sealed)
	if err != nil {
		return "", "", err
	}
	return res.GetNamespaceId(), res.GetFolder().GetId(), nil
}

// GrantAccess seals every epoch's key of vault ns to the user with this email (the old ones so they can read
// existing files), so the owner can then invite them (ShareFolder). The person must have set up encryption.
func (m *Manager) GrantAccess(ctx context.Context, ns, email string) error {
	set, err := m.VaultKeys(ctx, ns)
	if err != nil {
		return err
	}
	pk, err := m.Server.GetPublicKey(ctx, email)
	if err != nil {
		return err
	}
	pub, err := publicKey(pk.GetPublicKey())
	if err != nil {
		return err
	}
	var keys []*v1.NamespaceKey
	for ep, vk := range set.Keys {
		sealed, err := crypto.SealVaultKey(pub, vk)
		if err != nil {
			return err
		}
		keys = append(keys, &v1.NamespaceKey{UserId: pk.GetUserId(), Epoch: ep, WrappedKey: sealed})
	}
	return m.Server.PutNamespaceKeys(ctx, ns, keys)
}

func publicKey(b []byte) (crypto.Key, error) {
	var pub crypto.Key
	if copy(pub[:], b) != len(pub) || len(b) != len(pub) {
		return pub, errors.New("the server returned a malformed public key")
	}
	return pub, nil
}

// Rotate starts a new key epoch for vault ns: a fresh random key sealed to every current member. Content
// uploaded from now on is encrypted under it; older files stay readable with their epoch's key (ADR 0012). It
// retries when the member list changes or someone else rotates at the same moment. Needs owner or editor rights.
func (m *Manager) Rotate(ctx context.Context, ns string) error { return m.rotate(ctx, ns, false) }

// RotateIfRequired rotates only while a member's departure still owes a rotation; when someone else already
// rotated it does nothing. It implements syncengine.VaultRotator.
func (m *Manager) RotateIfRequired(ctx context.Context, ns string) error {
	return m.rotate(ctx, ns, true)
}

func (m *Manager) rotate(ctx context.Context, ns string, onlyIfRequired bool) error {
	var err error
	for range 4 {
		if err = m.rotateOnce(ctx, ns, onlyIfRequired); apierr.Reason(err) != v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH &&
			connect.CodeOf(err) != connect.CodeFailedPrecondition {
			return err
		}
	}
	return err
}

func (m *Manager) rotateOnce(ctx context.Context, ns string, onlyIfRequired bool) error {
	if _, err := m.keyPair(ctx); err != nil { // locked: fail before touching the server
		return err
	}
	res, err := m.Server.ListVaultMembers(ctx, ns)
	if err != nil {
		return err
	}
	if onlyIfRequired && !res.GetRotationRequired() {
		return nil
	}
	vk, err := crypto.NewVaultKey()
	if err != nil {
		return err
	}
	epoch := res.GetKeyEpoch() + 1
	keys := make([]*v1.NamespaceKey, 0, len(res.GetMembers()))
	for _, mem := range res.GetMembers() {
		pub, err := publicKey(mem.GetPublicKey())
		if err != nil {
			return fmt.Errorf("member %s has no usable public key: %w", mem.GetUserId(), err)
		}
		sealed, err := crypto.SealVaultKey(pub, vk)
		if err != nil {
			return err
		}
		keys = append(keys, &v1.NamespaceKey{UserId: mem.GetUserId(), Epoch: epoch, WrappedKey: sealed})
	}
	return m.Server.RotateNamespaceKey(ctx, ns, epoch, keys)
}

// RemoveMember removes the member with this email from vault ns (owner only) and rotates the key, so the
// removed person cannot decrypt anything uploaded afterwards.
func (m *Manager) RemoveMember(ctx context.Context, ns, email string) error {
	members, err := m.Server.ListMembers(ctx, ns)
	if err != nil {
		return err
	}
	for _, mem := range members {
		if strings.EqualFold(mem.GetEmail(), email) {
			if err := m.Server.RemoveMember(ctx, ns, mem.GetUserId()); err != nil {
				return err
			}
			return m.Rotate(ctx, ns)
		}
	}
	return fmt.Errorf("%s is not a member of this vault", email)
}
