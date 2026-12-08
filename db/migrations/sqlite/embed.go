// Package sqlitemigrations embeds goose migrations for Clyp Local.
package sqlitemigrations

import "embed"

// FS contains the SQLite migration files.
//
//go:embed *.sql
var FS embed.FS
