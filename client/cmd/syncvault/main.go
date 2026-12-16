// Command syncvault is the desktop sync client: it keeps a folder in sync with the user's
// SyncVault namespace, with a tray icon, and a CLI that controls the running daemon.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

const usage = `usage: syncvault <command> [flags]

commands:
  login --server <url> [--root <dir>] [--password]   link this computer (opens the browser)
  start [--headless]                                  run the sync daemon (with a tray icon)
  status                                              show what the daemon is doing
  pause | resume                                      stop or restart syncing
  conflicts                                           list conflicted copies
  keys setup|unlock|lock|passphrase                   end-to-end encryption keys (passphrase and recovery key)
  vault create <name>                                 create an encrypted vault folder
  vault share <name> <email> [--role editor|viewer]   share a vault you own with another account
  vault rotate <name>                                 new encryption key for new files (owner or editor)
  vault remove <name> <email>                         remove a member and rotate the key (owner)
  logout                                              revoke this device; files stay on disk
`

// command is a parsed command line.
type command struct {
	name     string
	server   string
	root     string
	password bool
	headless bool
	args     []string // positional arguments of `keys` and `vault`
	role     string
}

// sub is the first positional argument: the subcommand of `keys` and `vault`.
func (c command) sub() string {
	if len(c.args) == 0 {
		return ""
	}
	return c.args[0]
}

func parseArgs(args []string) (command, error) {
	if len(args) == 0 {
		return command{}, errors.New("missing command")
	}
	c := command{name: args[0]}
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch c.name {
	case "login":
		fs.StringVar(&c.server, "server", "", "server URL")
		fs.StringVar(&c.root, "root", "", "folder to sync")
		fs.BoolVar(&c.password, "password", false, "log in with email and password in the terminal")
	case "start":
		fs.BoolVar(&c.headless, "headless", false, "no tray icon")
	case "keys":
	case "vault":
		fs.StringVar(&c.role, "role", "editor", "role for the invited person")
	case "status", "pause", "resume", "conflicts", "logout":
	default:
		return command{}, fmt.Errorf("unknown command %q", c.name)
	}
	// Flags may come before or after the positional arguments (`vault share Tax a@b.c --role viewer`).
	for rest := args[1:]; ; {
		if err := fs.Parse(rest); err != nil {
			return command{}, err
		}
		if fs.NArg() == 0 || (c.name != "keys" && c.name != "vault") {
			break
		}
		c.args = append(c.args, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if left := fs.Args(); c.name != "keys" && c.name != "vault" && len(left) > 0 {
		c.args = left
	}
	if c.name != "keys" && c.name != "vault" && len(c.args) > 0 {
		return command{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if c.role != "" && c.role != "editor" && c.role != "viewer" {
		return command{}, fmt.Errorf("--role must be editor or viewer, got %q", c.role)
	}
	if c.name == "login" && c.server != "" {
		s, err := normaliseServer(c.server)
		if err != nil {
			return command{}, err
		}
		c.server = s
	}
	return c, nil
}

// normaliseServer accepts http(s)://host[:port] and drops any trailing slash.
func normaliseServer(s string) (string, error) {
	u, err := url.Parse(strings.TrimRight(s, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("--server must look like https://vault.example.com, got %q", s)
	}
	return u.Scheme + "://" + u.Host, nil
}

// config is ~/.syncvault/config.json.
type config struct {
	Server        string `json:"server"`
	Root          string `json:"root"`
	BandwidthKBps int    `json:"bandwidth_kbps"` // KiB/s per direction, 0 = unlimited; applied live by the daemon
	LaunchAtLogin bool   `json:"launch_at_login"`
}

// stateDir is ~/.syncvault, or $SYNCVAULT_HOME (lets several clients run on one machine).
func stateDir() (string, error) {
	if d := os.Getenv("SYNCVAULT_HOME"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".syncvault"), nil
}

func loadConfig(dir string) (config, error) {
	var c config
	b, err := os.ReadFile(filepath.Join(dir, "config.json")) //nolint:gosec // our own state dir
	if errors.Is(err, os.ErrNotExist) {
		return c, errors.New("not logged in: run `syncvault login --server <url>`")
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func saveConfig(dir string, c config) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
}

// platform is the DeviceInfo platform name of this OS.
func platform() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	c, err := parseArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "syncvault: %v\n\n%s", err, usage)
		return 2
	}
	dir, err := stateDir()
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		switch c.name {
		case "login":
			err = login(c, dir, stdout)
		case "start":
			err = start(c, dir, stdout)
		case "logout":
			err = logout(dir, stdout)
		case "keys":
			err = keysCmd(c, dir, stdout)
		case "vault":
			err = vaultCmd(c, dir, stdout)
		default:
			err = control(c.name, dir, stdout)
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "syncvault: %v\n", err)
		return 1
	}
	return 0
}
