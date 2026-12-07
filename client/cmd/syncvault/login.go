package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/term"

	"github.com/shreyaspachpor/syncvault/client/internal/auth"
	"github.com/shreyaspachpor/syncvault/client/internal/keychain"
	"github.com/shreyaspachpor/syncvault/client/internal/tray"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
	"github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1/syncvaultv1connect"
)

func login(c command, dir string, out io.Writer) error {
	cfg, _ := loadConfig(dir)
	if c.server == "" {
		c.server = cfg.Server
	}
	if c.server == "" {
		return errors.New("login needs --server <url> (the address of the SyncVault web app)")
	}
	cfg.Server = c.server
	if c.root != "" {
		cfg.Root = c.root
	}
	if cfg.Root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		cfg.Root = filepath.Join(home, "SyncVault")
	}
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return err
	}
	cfg.Root = root

	name, _ := os.Hostname()
	if name == "" {
		name = "My computer"
	}
	var l auth.Linked
	if c.password {
		l, err = passwordLogin(c.server, name, out)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		l, err = auth.LinkInBrowser(ctx, c.server, name, platform(), version, func(u string) error {
			_, _ = fmt.Fprintf(out, "Opening your browser to link this computer.\nIf nothing happens, open:\n  %s\n", u)
			_ = tray.Open(u) // the printed URL is the fallback
			return nil
		})
	}
	if err != nil {
		return err
	}
	if err := (keychain.OS{}).Save(c.server, keychain.Credentials{UserID: l.UserID, DeviceID: l.DeviceID, RefreshToken: l.RefreshToken}); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.Root, 0o750); err != nil {
		return err
	}
	if err := saveConfig(dir, cfg); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Linked. Your files will sync to %s.\nRun `syncvault start` to begin.\n", cfg.Root)
	return nil
}

func passwordLogin(server, name string, out io.Writer) (auth.Linked, error) {
	in := bufio.NewReader(os.Stdin)
	_, _ = fmt.Fprint(out, "Email: ")
	email, err := in.ReadString('\n')
	if err != nil {
		return auth.Linked{}, err
	}
	_, _ = fmt.Fprint(out, "Password: ")
	pw, err := term.ReadPassword(int(os.Stdin.Fd())) //nolint:gosec // Fd fits in int on every supported OS
	_, _ = fmt.Fprintln(out)
	if err != nil {
		return auth.Linked{}, fmt.Errorf("read password: %w", err)
	}
	client := syncvaultv1connect.NewAuthServiceClient(http.DefaultClient, server)
	res, err := client.Login(context.Background(), connect.NewRequest(&v1.LoginRequest{
		Email:    strings.TrimSpace(email),
		Password: string(pw),
		Device:   &v1.DeviceInfo{Name: name, Platform: platform(), ClientVersion: version},
	}))
	if err != nil {
		return auth.Linked{}, err
	}
	s := res.Msg.GetSession()
	return auth.Linked{UserID: s.GetUserId(), DeviceID: s.GetDeviceId(), AccessToken: s.GetAccessToken(), RefreshToken: s.GetRefreshToken()}, nil
}

// tokenSource loads this device's credentials for the configured server.
func tokenSource(cfg config) (*auth.TokenSource, error) {
	authClient := syncvaultv1connect.NewAuthServiceClient(http.DefaultClient, cfg.Server)
	return auth.NewTokenSource(cfg.Server, keychain.OS{}, auth.ConnectRefresher(authClient))
}

func logout(dir string, out io.Writer) error {
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	ts, err := tokenSource(cfg)
	if errors.Is(err, keychain.ErrNotFound) {
		_, _ = fmt.Fprintln(out, "Already logged out.")
		return nil
	}
	if err != nil {
		return err
	}
	devs := syncvaultv1connect.NewDeviceServiceClient(http.DefaultClient, cfg.Server, connect.WithInterceptors(ts.Bearer()))
	_, err = devs.RevokeDevice(context.Background(), connect.NewRequest(&v1.RevokeDeviceRequest{DeviceId: ts.DeviceID()}))
	if err != nil && !errors.Is(err, auth.ErrSignedOut) && connect.CodeOf(err) != connect.CodeUnauthenticated {
		return fmt.Errorf("revoke this device: %w (still logged in; try again when online)", err)
	}
	if err := (keychain.OS{}).Delete(cfg.Server); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Logged out. Your files stay in %s.\n", cfg.Root)
	return nil
}
