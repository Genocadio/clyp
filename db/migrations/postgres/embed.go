// Package postgresmigrations embeds goose migrations for Clyp Cloud.
package postgresmigrations

import "embed"

// FS contains the PostgreSQL migration files.
//
//go:embed *.sql
var FS embed.FS
