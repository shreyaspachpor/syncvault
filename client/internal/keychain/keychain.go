// Package keychain keeps the device's credentials in the OS keychain
// (Windows Credential Manager, macOS Keychain, Secret Service on Linux).
package keychain

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zalando/go-keyring"
)

// ErrNotFound means this computer is not linked to that server.
var ErrNotFound = errors.New("not logged in: run `syncvault login --server <url>`")

// Credentials are what a linked device needs to get access tokens.
type Credentials struct {
	UserID       string `json:"user_id"`
	DeviceID     string `json:"device_id"`
	RefreshToken string `json:"refresh_token"`
}

// Store loads and saves credentials per server URL.
type Store interface {
	Load(server string) (Credentials, error)
	Save(server string, c Credentials) error
	Delete(server string) error
}

const service = "syncvault"

// OS is the operating system's keychain.
type OS struct{}

// Load returns ErrNotFound when nothing is stored for server.
func (OS) Load(server string) (Credentials, error) {
	s, err := keyring.Get(service, server)
	if errors.Is(err, keyring.ErrNotFound) {
		return Credentials{}, ErrNotFound
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("keychain: %w", err)
	}
	var c Credentials
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return Credentials{}, fmt.Errorf("keychain: corrupt entry: %w", err)
	}
	return c, nil
}

// Save replaces the stored credentials for server.
func (OS) Save(server string, c Credentials) error {
	b, err := json.Marshal(c) //nolint:gosec // G117: storing the refresh token in the keychain is the point
	if err != nil {
		return err
	}
	if err := keyring.Set(service, server, string(b)); err != nil {
		return fmt.Errorf("keychain: %w", err)
	}
	return nil
}

// Delete removes the credentials; deleting nothing is not an error.
func (OS) Delete(server string) error {
	if err := keyring.Delete(service, server); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("keychain: %w", err)
	}
	return nil
}
