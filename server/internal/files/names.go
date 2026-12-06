package files

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"golang.org/x/text/unicode/norm"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// MaxNameBytes is the longest allowed name, after NFC normalisation.
const MaxNameBytes = 255

// ReasonError builds a Connect error carrying the spec's machine-readable reason.
func ReasonError(code connect.Code, reason v1.ErrorReason, msg string) error {
	e := connect.NewError(code, errors.New(msg))
	if d, err := connect.NewErrorDetail(&v1.ErrorDetail{Reason: reason}); err == nil {
		e.AddDetail(d)
	}
	return e
}

func nameInvalid(msg string) error {
	return ReasonError(connect.CodeInvalidArgument, v1.ErrorReason_ERROR_REASON_NAME_INVALID, msg)
}

// NameTaken is returned when a live sibling already has the name (compared case-insensitively).
func NameTaken() error {
	return ReasonError(connect.CodeAlreadyExists, v1.ErrorReason_ERROR_REASON_NAME_TAKEN, "a file or folder with this name already exists here")
}

// CleanName NFC-normalises a file or folder name and validates it against the spec's limits.
func CleanName(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", nameInvalid("name is not valid UTF-8")
	}
	n := norm.NFC.String(s)
	switch {
	case n == "" || n == "." || n == "..":
		return "", nameInvalid("name must not be empty, \".\" or \"..\"")
	case len(n) > MaxNameBytes:
		return "", nameInvalid("name is longer than 255 bytes")
	case strings.ContainsAny(n, "/\x00"):
		return "", nameInvalid("name must not contain \"/\" or NUL")
	}
	return n, nil
}

// ConflictName returns `base (conflicted copy from <device> <YYYY-MM-DD HHmm>).ext` (UTC). n > 1 adds a
// counter before the closing parenthesis for repeated conflicts in the same minute. The extension is the
// part after the last dot, unless that dot starts the name (".bashrc" has none). The base is shortened, on
// a rune boundary, so the result stays within MaxNameBytes.
func ConflictName(name, device string, at time.Time, n int) string {
	device = strings.NewReplacer("/", "-", "\x00", "").Replace(device)
	return suffixed(name, "conflicted copy from "+device, at, n)
}

// RestoredName returns `base (restored <YYYY-MM-DD HHmm>).ext` for an item restored from the trash into a
// folder where its name is now taken; n and the length rules work as in ConflictName.
func RestoredName(name string, at time.Time, n int) string { return suffixed(name, "restored", at, n) }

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
	if over := len(base) + len(suffix) - MaxNameBytes; over > 0 {
		cut := max(len(base)-over, 0)
		for cut > 0 && !utf8.RuneStart(base[cut]) {
			cut--
		}
		base = base[:cut]
	}
	out := base + suffix
	if len(out) > MaxNameBytes { // only when the device name and extension alone are too long
		out = out[:MaxNameBytes]
		for !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return norm.NFC.String(out)
}
