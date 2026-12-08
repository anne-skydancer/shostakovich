// SPDX-License-Identifier: GPL-3.0-only

// Package migrations embeds Shostakovich's ordered PostgreSQL schema migrations
// directly into the Go control-plane binaries while keeping plain .sql files
// available on disk for operator/DBA inspection.
package migrations

import (
	"embed"
	"io/fs"
	"sort"
	"strings"
)

//go:embed *.sql
var sqlFiles embed.FS

// File represents a single versioned SQL migration script.
type File struct {
	Version string
	SQL     string
}

// All returns all embedded *.sql migrations sorted strictly by lexical version prefix.
func All() ([]File, error) {
	entries, err := fs.ReadDir(sqlFiles, ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	out := make([]File, 0, len(names))
	for _, name := range names {
		raw, err := sqlFiles.ReadFile(name)
		if err != nil {
			return nil, err
		}
		out = append(out, File{
			Version: name,
			SQL:     string(raw),
		})
	}
	return out, nil
}
