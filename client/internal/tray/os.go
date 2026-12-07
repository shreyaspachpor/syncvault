// Package tray is the desktop client's tray icon plus the small OS integrations it needs
// (opening URLs and folders, notifications, launch at login).
package tray

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Open opens a URL in the browser or a folder in the file manager.
func Open(target string) error {
	// Targets are our own: the sync folder, the configured http(s) server URL or the login URL.
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target) //nolint:gosec // see above
	case "darwin":
		cmd = exec.Command("open", target) //nolint:gosec // see above
	default:
		cmd = exec.Command("xdg-open", target) //nolint:gosec // see above
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// winBalloon reads the text from the environment so file names can never be parsed as script.
const winBalloon = `Add-Type -AssemblyName System.Windows.Forms; $n = New-Object System.Windows.Forms.NotifyIcon; ` +
	`$n.Icon = [System.Drawing.SystemIcons]::Information; $n.Visible = $true; ` +
	`$n.ShowBalloonTip(8000, $env:SV_TITLE, $env:SV_BODY, 'Info'); Start-Sleep -Seconds 9; $n.Dispose()`

// Notify shows a desktop notification; failures are ignored (notifications are best effort).
func Notify(title, body string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", winBalloon)
		cmd.Env = append(os.Environ(), "SV_TITLE="+title, "SV_BODY="+body)
	case "darwin":
		// Title and body go in as argv, never into the script text.
		script := []string{"-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run"}
		cmd = exec.Command("osascript", append(script, title, body)...) //nolint:gosec // see above
	default:
		cmd = exec.Command("notify-send", "--app-name=SyncVault", "--", title, body) //nolint:gosec // argv, no shell
	}
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

const runKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

// SetLaunchAtLogin makes `<this executable> start` run when the user logs in, or stops it.
func SetLaunchAtLogin(enable bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		args := []string{"delete", runKey, "/v", "SyncVault", "/f"}
		if enable {
			args = []string{"add", runKey, "/v", "SyncVault", "/t", "REG_SZ", "/d", `"` + exe + `" start`, "/f"}
		}
		out, err := exec.Command("reg", args...).CombinedOutput()
		if err != nil && enable {
			return fmt.Errorf("reg add: %w: %s", err, out)
		}
		return nil // deleting a value that isn't there is fine
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path, content := launchFile(runtime.GOOS, home, os.Getenv("XDG_CONFIG_HOME"), exe)
	if !enable {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o600)
}

// launchFile is the macOS LaunchAgent or the XDG autostart entry for exe.
func launchFile(goos, home, xdgConfig, exe string) (path, content string) {
	if goos == "darwin" {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(exe))
		return filepath.Join(home, "Library", "LaunchAgents", "dev.syncvault.client.plist"),
			`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>dev.syncvault.client</string>
  <key>ProgramArguments</key><array><string>` + b.String() + `</string><string>start</string></array>
  <key>RunAtLoad</key><true/>
</dict></plist>
`
	}
	if xdgConfig == "" {
		xdgConfig = filepath.Join(home, ".config")
	}
	// Desktop-entry Exec quoting: wrap in double quotes, escape \ " ` $.
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`).Replace(exe)
	return filepath.Join(xdgConfig, "autostart", "syncvault.desktop"),
		"[Desktop Entry]\nType=Application\nName=SyncVault\nExec=\"" + quoted + "\" start\nX-GNOME-Autostart-enabled=true\n"
}
