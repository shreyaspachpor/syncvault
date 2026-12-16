package files

import (
	"errors"
	"strings"
	"unicode/utf8"

	"connectrpc.com/connect"
	"golang.org/x/text/unicode/norm"

	"github.com/shreyaspachpor/syncvault/pkg/names"
	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

// MaxNameBytes is the longest allowed name, after NFC normalisation.
const MaxNameBytes = names.MaxBytes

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

// MoveCycle is returned when a Move would put a folder inside its own subtree. The move is dropped; the
// caller undoes it locally (ADR 0013).
func MoveCycle() error {
	return ReasonError(connect.CodeFailedPrecondition, v1.ErrorReason_ERROR_REASON_MOVE_CYCLE, "a folder cannot be moved into itself or one of its subfolders")
}
