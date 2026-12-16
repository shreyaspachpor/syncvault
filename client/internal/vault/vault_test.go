package vault

import (
	"context"
	"errors"
	"testing"

	"github.com/shreyaspachpor/syncvault/pkg/crypto"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// fakeServer is a user directory and key store in memory.
type fakeServer struct {
	me     string
	users  map[string]*v1.GetMyKeysResponse // by user id
	emails map[string]string
	vaults map[string]map[string][]byte // namespace -> user -> wrapped key
}

func newFake() *fakeServer {
	return &fakeServer{users: map[string]*v1.GetMyKeysResponse{}, emails: map[string]string{}, vaults: map[string]map[string][]byte{}}
}

func (f *fakeServer) as(id, email string) *fakeAs { f.emails[email] = id; return &fakeAs{f, id} }

type fakeAs struct {
	*fakeServer
	id string
}

func (f *fakeAs) SetupKeys(_ context.Context, m *v1.SetupKeysRequest) error {
	f.users[f.id] = &v1.GetMyKeysResponse{PublicKey: m.GetPublicKey(), EncryptedPrivateKey: m.GetEncryptedPrivateKey(), KdfSalt: m.GetKdfSalt(),
		KdfParams: m.GetKdfParams(), RecoveryEncryptedPrivateKey: m.GetRecoveryEncryptedPrivateKey()}
	return nil
}
func (f *fakeAs) GetMyKeys(context.Context) (*v1.GetMyKeysResponse, error) { return f.users[f.id], nil }
func (f *fakeAs) ChangePassphrase(_ context.Context, m *v1.ChangePassphraseRequest) error {
	u := f.users[f.id]
	u.EncryptedPrivateKey, u.KdfSalt, u.KdfParams = m.GetEncryptedPrivateKey(), m.GetKdfSalt(), m.GetKdfParams()
	return nil
}
func (f *fakeAs) GetPublicKey(_ context.Context, email string) (*v1.GetPublicKeyResponse, error) {
	id := f.emails[email]
	return &v1.GetPublicKeyResponse{UserId: id, PublicKey: f.users[id].GetPublicKey()}, nil
}
func (f *fakeAs) CreateVault(_ context.Context, _ string, wrapped []byte) (*v1.CreateVaultResponse, error) {
	ns := "ns-" + f.id
	f.vaults[ns] = map[string][]byte{f.id: wrapped}
	return &v1.CreateVaultResponse{NamespaceId: ns, Folder: &v1.FileInfo{Id: "mount"}}, nil
}
func (f *fakeAs) PutNamespaceKeys(_ context.Context, ns string, keys []*v1.NamespaceKey) error {
	for _, k := range keys {
		f.vaults[ns][k.GetUserId()] = k.GetWrappedKey()
	}
	return nil
}
func (f *fakeAs) GetNamespaceKey(_ context.Context, ns string) (*v1.GetNamespaceKeyResponse, error) {
	w, ok := f.vaults[ns][f.id]
	if !ok {
		return nil, errors.New("not found")
	}
	return &v1.GetNamespaceKeyResponse{Encrypted: true, WrappedKey: w}, nil
}

type memStore struct {
	k  crypto.Key
	ok bool
}

func (s *memStore) Load() (crypto.Key, error) {
	if !s.ok {
		return crypto.Key{}, ErrLocked
	}
	return s.k, nil
}
func (s *memStore) Save(k crypto.Key) error { s.k, s.ok = k, true; return nil }
func (s *memStore) Delete() error           { s.ok = false; return nil }

func manager(srv Server) (*Manager, *memStore) {
	st := &memStore{}
	return &Manager{Server: srv, Store: st, KDF: crypto.KDFParams{Time: 1, MemoryKiB: 64}}, st
}

func TestSetupUnlockRecoverAndChangePassphrase(t *testing.T) {
	ctx := t.Context()
	f := newFake()
	m, st := manager(f.as("alice", "alice@example.com"))
	recovery, err := m.Setup(ctx, "short")
	if err == nil {
		t.Fatal("accepted a short passphrase")
	}
	if recovery, err = m.Setup(ctx, "correct horse battery"); err != nil || recovery == "" {
		t.Fatalf("setup: %q, %v", recovery, err)
	}
	priv := st.k

	// A second computer: locked until the passphrase or the recovery key is entered.
	m2, st2 := manager(f.as("alice", "alice@example.com"))
	if _, err := m2.VaultKey(ctx, "x"); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked manager: %v", err)
	}
	if err := m2.Unlock(ctx, "wrong passphrase"); err == nil {
		t.Fatal("wrong passphrase unlocked")
	}
	if err := m2.Unlock(ctx, "correct horse battery"); err != nil || st2.k != priv {
		t.Fatalf("unlock: %v", err)
	}
	m3, st3 := manager(f.as("alice", "alice@example.com"))
	if err := m3.Unlock(ctx, recovery); err != nil || st3.k != priv {
		t.Fatalf("recovery unlock: %v", err)
	}
	if err := m3.ChangePassphrase(ctx, "a brand new passphrase"); err != nil {
		t.Fatal(err)
	}
	m4, st4 := manager(f.as("alice", "alice@example.com"))
	if m4.Unlock(ctx, "correct horse battery") == nil {
		t.Fatal("old passphrase still works")
	}
	if err := m4.Unlock(ctx, "a brand new passphrase"); err != nil || st4.k != priv {
		t.Fatalf("new passphrase: %v", err)
	}
	if err := m4.Lock(); err != nil {
		t.Fatal(err)
	}
	if _, err := m4.VaultKey(ctx, "x"); !errors.Is(err, ErrLocked) {
		t.Fatal("still unlocked after Lock")
	}
}

func TestVaultKeyIsSharedBySealing(t *testing.T) {
	ctx := t.Context()
	f := newFake()
	alice, _ := manager(f.as("alice", "alice@example.com"))
	bob, _ := manager(f.as("bob", "bob@example.com"))
	for _, m := range []*Manager{alice, bob} {
		if _, err := m.Setup(ctx, "passphrase one"); err != nil {
			t.Fatal(err)
		}
	}
	ns, folder, err := alice.CreateVault(ctx, "Secrets")
	if err != nil || folder != "mount" {
		t.Fatalf("create vault: %v", err)
	}
	ak, err := alice.VaultKey(ctx, ns)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bob.VaultKey(ctx, ns); err == nil {
		t.Fatal("bob has a key before being granted one")
	}
	if err := alice.GrantAccess(ctx, ns, "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	if bk, err := bob.VaultKey(ctx, ns); err != nil || bk != ak {
		t.Fatalf("bob's key: %v", err)
	}
}
