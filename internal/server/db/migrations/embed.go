// Package migrations embeds the goose migrations of the app tables on
// Postgres. 00001 is the baseline the app tables moved to Postgres with
// (docs/design/2026-10-30-app-tables-to-postgres.md); a later change to
// the tables is a migration after it. Every text column is COLLATE "C",
// which appdb's TestMigrationsCollateText checks.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
