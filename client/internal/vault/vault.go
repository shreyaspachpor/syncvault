// Package vault is the desktop client's end-to-end encryption: key setup with a passphrase and a recovery key,
// unlocking the private key on this computer, and opening and sharing vault keys. All cryptography is in
// pkg/crypto; the server only ever sees wrapped secrets (ADR 0010).
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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

// VaultKey returns the key of vault namespace ns. It implements syncengine.VaultKeys.
func (m *Manager) VaultKey(ctx context.Context, ns string) (crypto.Key, error) {
	kp, err := m.keyPair(ctx)
	if err != nil {
		return crypto.Key{}, err
	}
	res, err := m.Server.GetNamespaceKey(ctx, ns)
	if err != nil {
		return crypto.Key{}, err
	}
	if !res.GetEncrypted() {
		return crypto.Key{}, errors.New("not a vault")
	}
	return crypto.OpenVaultKey(kp, res.GetWrappedKey())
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

// GrantAccess seals vault ns's key to the user with this email, so the owner can then invite them
// (ShareFolder). The person must have set up encryption themselves.
func (m *Manager) GrantAccess(ctx context.Context, ns, email string) error {
	vk, err := m.VaultKey(ctx, ns)
	if err != nil {
		return err
	}
	pk, err := m.Server.GetPublicKey(ctx, email)
	if err != nil {
		return err
	}
	var pub crypto.Key
	if copy(pub[:], pk.GetPublicKey()) != len(pub) {
		return errors.New("the server returned a malformed public key")
	}
	sealed, err := crypto.SealVaultKey(pub, vk)
	if err != nil {
		return err
	}
	return m.Server.PutNamespaceKeys(ctx, ns, []*v1.NamespaceKey{{UserId: pk.GetUserId(), WrappedKey: sealed}})
}
