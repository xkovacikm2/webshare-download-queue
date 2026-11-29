// Package webui embeds the production Vite build in the service binary.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed dist
var assets embed.FS

// Files exposes the frontend with its index at the root.
func Files() (fs.FS, error) { return fs.Sub(assets, "dist") }
