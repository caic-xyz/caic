// embedded frontend: go:embed dist, built web UI assets

// Package frontend embeds the built frontend assets.
package frontend

import "embed"

//go:embed dist

// Files contains the built frontend assets.
var Files embed.FS
