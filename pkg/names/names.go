// Package names holds the file-name rules shared by the server and the client.
package names

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// MaxBytes is the longest allowed name, after NFC normalisation.
const MaxBytes = 255

// IsConflict reports whether name looks like one ConflictName produced.
func IsConflict(name string) bool { return strings.Contains(name, " (conflicted copy from ") }

// Conflict returns `base (conflicted copy from <device> <YYYY-MM-DD HHmm>).ext` (UTC). n > 1 adds a
// counter before the closing parenthesis for repeated conflicts in the same minute. The extension is the
// part after the last dot, unless that dot starts the name (".bashrc" has none). The base is shortened, on
// a rune boundary, so the result stays within MaxBytes.
func Conflict(name, device string, at time.Time, n int) string {
	// Backslash too: the name lands on Windows disks via the desktop client.
	device = strings.NewReplacer("/", "-", "\\", "-", "\x00", "").Replace(device)
	return suffixed(name, "conflicted copy from "+device, at, n)
}

// Restored returns `base (restored <YYYY-MM-DD HHmm>).ext` for an item restored from the trash into a
// folder where its name is now taken; n and the length rules work as in Conflict.
func Restored(name string, at time.Time, n int) string { return suffixed(name, "restored", at, n) }

func suffixed(name, label string, at time.Time, n int) string {
	base, ext := name, ""
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		base, ext = name[:i], name[i:]
	}
	suffix := " (" + label + " " + at.UTC().Format("2006-01-02 1504")
	if n > 1 {
		suffix += fmt.Sprintf(" %d", n)
	}
	suffix += ")" + ext
	if over := len(base) + len(suffix) - MaxBytes; over > 0 {
		cut := max(len(base)-over, 0)
		for cut > 0 && !utf8.RuneStart(base[cut]) {
			cut--
		}
		base = base[:cut]
	}
	out := base + suffix
	if len(out) > MaxBytes { // only when the device name and extension alone are too long
		out = out[:MaxBytes]
		for !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return norm.NFC.String(out)
}
