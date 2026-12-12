// Package web embeds the built status page so the portal can serve it from one binary.
//
// dist/ is the output of `npm run build` in this directory. Only dist/.gitkeep is
// committed, so a checkout builds without Node; the portal serves an empty page until
// the build has run.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist is the built app, rooted at dist/: index.html and assets/ at the top level.
var Dist fs.FS

func init() {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	Dist = sub
}
