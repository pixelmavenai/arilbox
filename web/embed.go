// Package web embeds the built web UI (web/dist, produced by `npm run build`).
// A checkout without a build embeds only dist/.gitkeep; the daemon then
// serves a short "UI not built" page.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built UI files, rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// Programmer error: fs.Sub only fails for an invalid path, and
		// "dist" is a constant.
		panic(err)
	}
	return sub
}
