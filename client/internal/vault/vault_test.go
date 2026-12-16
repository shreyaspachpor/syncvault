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
	users  map[string]*v1.GetMyKeysResponse // by user id
	emails map[string]string
	vaults map[string]*fakeVault
}

func newFake() *fakeServer {
	return &fakeServer{users: map[string]*v1.GetMyKeysResponse{}, emails: map[string]string{}, vaults: map[string]*fakeVault{}}
}

func (f *fakeServer) as(id, email string) *fakeAs { f.emails[email] = id; return &fakeAs{f, id} }

// fakeVault is the server's view of a vault: its epoch and each member's sealed keys per epoch.
type fakeVault struct {
	epoch uint32
	keys  map[string]map[uint32][]byte // user -> epoch -> wrapped key
}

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
	f.vaults[ns] = &fakeVault{epoch: 1, keys: map[string]map[uint32][]byte{f.id: {1: wrapped}}}
	return &v1.CreateVaultResponse{NamespaceId: ns, Folder: &v1.FileInfo{Id: "mount"}}, nil
}
func (f *fakeAs) PutNamespaceKeys(_ context.Context, ns string, keys []*v1.NamespaceKey) error {
	for _, k := range keys {
		if f.vaults[ns].keys[k.GetUserId()] == nil {
			f.vaults[ns].keys[k.GetUserId()] = map[uint32][]byte{}
		}
		f.vaults[ns].keys[k.GetUserId()][k.GetEpoch()] = k.GetWrappedKey()
	}
	return nil
}
func (f *fakeAs) GetNamespaceKey(_ context.Context, ns string) (*v1.GetNamespaceKeyResponse, error) {
	v := f.vaults[ns]
	mine := v.keys[f.id]
	if mine[v.epoch] == nil {
		return nil, errors.New("not found")
	}
	out := &v1.GetNamespaceKeyResponse{Encrypted: true, WrappedKey: mine[v.epoch], KeyEpoch: v.epoch}
	for ep := uint32(1); ep <= v.epoch; ep++ {
		if w := mine[ep]; w != nil {
			out.Keys = append(out.Keys, &v1.NamespaceKey{Epoch: ep, WrappedKey: w})
		}
	}
	return out, nil
}
func (f *fakeAs) ListVaultMembers(_ context.Context, ns string) (*v1.ListVaultMembersResponse, error) {
	v := f.vaults[ns]
	out := &v1.ListVaultMembersResponse{KeyEpoch: v.epoch}
	for u := range v.keys {
		out.Members = append(out.Members, &v1.VaultMember{UserId: u, PublicKey: f.users[u].GetPublicKey()})
	}
	return out, nil
}
func (f *fakeAs) RotateNamespaceKey(_ context.Context, ns string, epoch uint32, keys []*v1.NamespaceKey) error {
	v := f.vaults[ns]
	if epoch != v.epoch+1 || len(keys) != len(v.keys) {
		return errors.New("stale or incomplete")
	}
	for _, k := range keys {
		v.keys[k.GetUserId()][epoch] = k.GetWrappedKey()
	}
	v.epoch = epoch
	return nil
}
func (f *fakeAs) ListMembers(_ context.Context, ns string) ([]*v1.Member, error) {
	var out []*v1.Member
	for u := range f.vaults[ns].keys {
		for email, id := range f.emails {
			if id == u {
				out = append(out, &v1.Member{UserId: u, Email: email})
			}
		}
	}
	return out, nil
}
func (f *fakeAs) RemoveMember(_ context.Context, ns, user string) error {
	delete(f.vaults[ns].keys, user)
	return nil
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
	_, err := m.Setup(ctx, "short")
	if err == nil {
		t.Fatal("accepted a short passphrase")
	}
	var recovery string
	if recovery, err = m.Setup(ctx, "correct horse battery"); err != nil || recovery == "" {
		t.Fatalf("setup: %q, %v", recovery, err)
	}
	priv := st.k

	// A second computer: locked until the passphrase or the recovery key is entered.
	m2, st2 := manager(f.as("alice", "alice@example.com"))
	if _, err := m2.VaultKeys(ctx, "x"); !errors.Is(err, ErrLocked) {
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
	if _, err := m4.VaultKeys(ctx, "x"); !errors.Is(err, ErrLocked) {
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
	ak, err := alice.VaultKeys(ctx, ns)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bob.VaultKeys(ctx, ns); err == nil {
		t.Fatal("bob has a key before being granted one")
	}
	if err := alice.GrantAccess(ctx, ns, "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	if bk, err := bob.VaultKeys(ctx, ns); err != nil || bk.Keys[1] != ak.Keys[1] || bk.Epoch != 1 {
		t.Fatalf("bob's key: %v", err)
	}

	// Rotation: the epoch advances and both members open the new key; removing bob and rotating shuts him out
	// of everything that comes after, while alice still opens the old key.
	if err := alice.Rotate(ctx, ns); err != nil {
		t.Fatal(err)
	}
	a2, _ := alice.VaultKeys(ctx, ns)
	b2, err := bob.VaultKeys(ctx, ns)
	if err != nil || a2.Epoch != 2 || b2.Keys[2] != a2.Keys[2] || a2.Keys[2] == a2.Keys[1] || a2.Keys[1] != ak.Keys[1] || b2.Keys[1] != ak.Keys[1] {
		t.Fatalf("after rotation: %+v %+v %v", a2, b2, err)
	}
	if err := alice.RemoveMember(ctx, ns, "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	a3, err := alice.VaultKeys(ctx, ns)
	if err != nil || a3.Epoch != 3 || len(a3.Keys) != 3 {
		t.Fatalf("after removal: %+v %v", a3, err)
	}
	if _, err := bob.VaultKeys(ctx, ns); err == nil {
		t.Fatal("bob still gets keys after being removed")
	}
	if err := alice.RemoveMember(ctx, ns, "nobody@example.com"); err == nil {
		t.Fatal("removed a non-member")
	}
}
