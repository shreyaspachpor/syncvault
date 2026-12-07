//go:build darwin && !cgo

package tray

import "context"

// Run is unavailable: the macOS tray needs cgo. Build natively on a Mac (CGO_ENABLED=1).
func Run(context.Context, Menu) error { return ErrUnsupported }
