// Package web embeds the UI.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static templates
var files embed.FS

// Static returns the files that are served as they are.
func Static() fs.FS { return sub("static") }

// Templates returns the HTML templates.
func Templates() fs.FS { return sub("templates") }

func sub(dir string) fs.FS {
	f, err := fs.Sub(files, dir)
	if err != nil {
		panic(err) // only for an invalid path
	}
	return f
}
