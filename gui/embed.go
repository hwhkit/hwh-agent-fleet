// Package gui embeds the web console served by the hub at /.
//
// M1 ships a dependency-free console (plain HTML + ES modules) so the hub
// stays a single binary with no Node toolchain in the build. The planned
// React/Tauri console (gui/README.md) will replace web/ without changing the
// API it talks to.
package gui

import (
	"embed"
	"io/fs"
)

//go:embed web
var files embed.FS

// FS returns the console's static files rooted at web/.
func FS() fs.FS {
	sub, err := fs.Sub(files, "web")
	if err != nil {
		panic(err)
	}
	return sub
}
