package vault

import (
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/zalando/go-keyring"

	"github.com/shreyaspachpor/syncvault/pkg/crypto"
)

// OSStore keeps the unlocked private key in the operating system's keychain, one entry per server.
type OSStore struct{ Server string }

const keychainService = "syncvault"

func (s OSStore) account() string { return s.Server + "#e2ee-private-key" }

// Load returns ErrLocked when the key has not been unlocked on this computer.
func (s OSStore) Load() (crypto.Key, error) {
	var k crypto.Key
	v, err := keyring.Get(keychainService, s.account())
	if errors.Is(err, keyring.ErrNotFound) {
		return k, ErrLocked
	}
	if err != nil {
		return k, fmt.Errorf("keychain: %w", err)
	}
	b, err := hex.DecodeString(v)
	if err != nil || len(b) != len(k) {
		return k, errors.New("keychain: corrupt encryption key entry; run `syncvault keys unlock`")
	}
	copy(k[:], b)
	return k, nil
}

// Save stores the private key.
func (s OSStore) Save(k crypto.Key) error {
	if err := keyring.Set(keychainService, s.account(), hex.EncodeToString(k[:])); err != nil {
		return fmt.Errorf("keychain: %w", err)
	}
	return nil
}

// Delete forgets the key; deleting nothing is not an error.
func (s OSStore) Delete() error {
	if err := keyring.Delete(keychainService, s.account()); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("keychain: %w", err)
	}
	return nil
}
