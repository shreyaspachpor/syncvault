// Package migrations embeds the goose SQL migrations so the server runs them on startup.
package migrations

import "embed"

// FS holds every migration file.
//
//go:embed *.sql
var FS embed.FS
