// Package migrations embeds the append-only SQL migrations.
package migrations

import "embed"

//go:embed *.up.sql
var FS embed.FS
