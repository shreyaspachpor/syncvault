package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/shreyaspachpor/syncvault/client/internal/api"
	"github.com/shreyaspachpor/syncvault/client/internal/vault"
	"github.com/shreyaspachpor/syncvault/pkg/apierr"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// recoveryWarning is shown with the recovery key, once.
const recoveryWarning = `Your recovery key is shown ONCE. Write it down and keep it somewhere safe.

    %s

If you lose BOTH your passphrase and this recovery key, the files in your vaults
cannot be recovered by anyone, including the server's operator.
`

// readSecret reads one line without echo from a terminal, or plainly from a pipe (for scripts and tests).
func readSecret(out io.Writer, in *bufio.Reader, prompt string) (string, error) {
	_, _ = fmt.Fprint(out, prompt)
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) { //nolint:gosec // Fd fits in int on every supported OS
		b, err := term.ReadPassword(fd)
		_, _ = fmt.Fprintln(out)
		return string(b), err
	}
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// manager builds the vault manager for the configured server.
func manager(cfg config) (*vault.Manager, *api.Client, error) {
	ts, err := tokenSource(cfg)
	if err != nil {
		return nil, nil, err
	}
	c := api.New(cfg.Server, ts)
	return &vault.Manager{Server: c, Store: vault.OSStore{Server: cfg.Server}}, c, nil
}

// keysCmd implements `syncvault keys setup|unlock|lock|passphrase`.
func keysCmd(c command, dir string, out io.Writer) error {
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	m, _, err := manager(cfg)
	if err != nil {
		return err
	}
	in := bufio.NewReader(os.Stdin)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	switch c.sub() {
	case "setup":
		p, err := readSecret(out, in, "Choose a passphrase: ")
		if err != nil {
			return err
		}
		again, err := readSecret(out, in, "Repeat it: ")
		if err != nil {
			return err
		}
		if p != again {
			return errors.New("the passphrases differ")
		}
		recovery, err := m.Setup(ctx, p)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "\n"+recoveryWarning+"\nEncryption is set up and unlocked on this computer.\n", recovery)
	case "unlock":
		s, err := readSecret(out, in, "Passphrase (or recovery key): ")
		if err != nil {
			return err
		}
		if err := m.Unlock(ctx, s); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "Unlocked. Vaults start syncing within a minute.")
	case "lock":
		if err := m.Lock(); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "Locked. Vaults stop syncing when the daemon next restarts.")
	case "passphrase":
		p, err := readSecret(out, in, "New passphrase: ")
		if err != nil {
			return err
		}
		if err := m.ChangePassphrase(ctx, p); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "Passphrase changed. The recovery key is unchanged.")
	default:
		return errors.New("usage: syncvault keys setup|unlock|lock|passphrase")
	}
	return nil
}

// vaultCmd implements `syncvault vault create <name>`, `vault rotate|remove` and `syncvault vault share <name> <email> [--role editor|viewer]`.
func vaultCmd(c command, dir string, out io.Writer) error {
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	m, cl, err := manager(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	switch c.sub() {
	case "create":
		if len(c.args) != 2 {
			return errors.New("usage: syncvault vault create <name>")
		}
		if _, _, err := m.CreateVault(ctx, c.args[1]); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Vault %q created. It appears in your SyncVault folder within a minute.\n", c.args[1])
	case "share":
		if len(c.args) != 3 {
			return errors.New("usage: syncvault vault share <name> <email> [--role editor|viewer]")
		}
		list, err := cl.ListSharedWithMe(ctx)
		if err != nil {
			return err
		}
		for _, f := range list {
			if f.GetEncrypted() && f.GetRole() == "owner" && strings.EqualFold(f.GetMountName(), c.args[1]) {
				// A rotation between sealing and inviting makes the invite fail as stale: seal the new key and retry.
				for attempt := 0; ; attempt++ {
					if err := m.GrantAccess(ctx, f.GetNamespaceId(), c.args[2]); err != nil {
						return err
					}
					err := cl.ShareFolder(ctx, f.GetMountId(), &v1.Invite{Email: c.args[2], Role: c.role})
					if err == nil {
						break
					}
					if attempt >= 3 || apierr.Reason(err) != v1.ErrorReason_ERROR_REASON_STALE_KEY_EPOCH {
						return err
					}
				}
				_, _ = fmt.Fprintf(out, "Shared %q with %s as %s.\n", f.GetMountName(), c.args[2], c.role)
				return nil
			}
		}
		return fmt.Errorf("you own no vault named %q", c.args[1])
	case "rotate":
		if len(c.args) != 2 {
			return errors.New("usage: syncvault vault rotate <name>")
		}
		f, err := findVault(ctx, cl, c.args[1], "owner", "editor")
		if err != nil {
			return err
		}
		if err := m.Rotate(ctx, f.GetNamespaceId()); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Rotated the key of %q. Devices pick it up within a minute; older files stay readable.\n", f.GetMountName())
	case "remove":
		if len(c.args) != 3 {
			return errors.New("usage: syncvault vault remove <name> <email>")
		}
		f, err := findVault(ctx, cl, c.args[1], "owner")
		if err != nil {
			return err
		}
		if err := m.RemoveMember(ctx, f.GetNamespaceId(), c.args[2]); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Removed %s from %q and rotated its key.\n", c.args[2], f.GetMountName())
	default:
		return errors.New("usage: syncvault vault create|share|rotate|remove")
	}
	return nil
}

// findVault finds a vault by its folder name among those the caller holds with one of the roles.
func findVault(ctx context.Context, cl *api.Client, name string, roles ...string) (*v1.SharedFolder, error) {
	list, err := cl.ListSharedWithMe(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range list {
		if f.GetEncrypted() && strings.EqualFold(f.GetMountName(), name) && slices.Contains(roles, f.GetRole()) {
			return f, nil
		}
	}
	return nil, fmt.Errorf("you have no vault named %q that you may do this to", name)
}
