package api

import (
	"context"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// SetupKeys stores the user's wrapped key pair (once).
func (c *Client) SetupKeys(ctx context.Context, m *v1.SetupKeysRequest) error {
	_, err := call(ctx, c.keys.SetupKeys, m)
	return err
}

// GetMyKeys returns the user's public key and wrapped private key.
func (c *Client) GetMyKeys(ctx context.Context) (*v1.GetMyKeysResponse, error) {
	return call(ctx, c.keys.GetMyKeys, &v1.GetMyKeysRequest{})
}

// ChangePassphrase replaces the passphrase wrapping of the private key.
func (c *Client) ChangePassphrase(ctx context.Context, m *v1.ChangePassphraseRequest) error {
	_, err := call(ctx, c.keys.ChangePassphrase, m)
	return err
}

// GetPublicKey looks up another user's public key by email.
func (c *Client) GetPublicKey(ctx context.Context, email string) (*v1.GetPublicKeyResponse, error) {
	return call(ctx, c.keys.GetPublicKey, &v1.GetPublicKeyRequest{Email: email})
}

// CreateVault creates an encrypted shared namespace and its mount folder.
func (c *Client) CreateVault(ctx context.Context, name string, wrappedKey []byte) (*v1.CreateVaultResponse, error) {
	return call(ctx, c.keys.CreateVault, &v1.CreateVaultRequest{Name: name, WrappedKey: wrappedKey})
}

// PutNamespaceKeys stores vault keys sealed to other users (vault owner only).
func (c *Client) PutNamespaceKeys(ctx context.Context, ns string, keys []*v1.NamespaceKey) error {
	_, err := call(ctx, c.keys.PutNamespaceKeys, &v1.PutNamespaceKeysRequest{NamespaceId: ns, Keys: keys})
	return err
}

// GetNamespaceKey returns whether ns is a vault and the caller's sealed copy of its key.
func (c *Client) GetNamespaceKey(ctx context.Context, ns string) (*v1.GetNamespaceKeyResponse, error) {
	return call(ctx, c.keys.GetNamespaceKey, &v1.GetNamespaceKeyRequest{NamespaceId: ns})
}

// ShareFolder invites users to a folder (or to an already shared folder or vault).
func (c *Client) ShareFolder(ctx context.Context, folderID string, invites ...*v1.Invite) error {
	_, err := call(ctx, c.share.ShareFolder, &v1.ShareFolderRequest{FolderId: folderID, Invites: invites})
	return err
}

// RotateNamespaceKey starts key epoch newEpoch with keys sealed to every current member.
func (c *Client) RotateNamespaceKey(ctx context.Context, ns string, newEpoch uint32, keys []*v1.NamespaceKey) error {
	_, err := call(ctx, c.keys.RotateNamespaceKey, &v1.RotateNamespaceKeyRequest{NamespaceId: ns, NewEpoch: newEpoch, Keys: keys})
	return err
}

// ListVaultMembers returns the vault's current epoch and every member's public key.
func (c *Client) ListVaultMembers(ctx context.Context, ns string) (*v1.ListVaultMembersResponse, error) {
	return call(ctx, c.keys.ListVaultMembers, &v1.ListVaultMembersRequest{NamespaceId: ns})
}

// ListMembers returns the members of a shared namespace.
func (c *Client) ListMembers(ctx context.Context, ns string) ([]*v1.Member, error) {
	res, err := call(ctx, c.share.ListMembers, &v1.ListMembersRequest{NamespaceId: ns})
	return res.GetMembers(), err
}

// RemoveMember removes a member from a shared namespace (owner only).
func (c *Client) RemoveMember(ctx context.Context, ns, userID string) error {
	_, err := call(ctx, c.share.RemoveMember, &v1.RemoveMemberRequest{NamespaceId: ns, UserId: userID})
	return err
}
