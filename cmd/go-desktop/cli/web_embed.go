//go:build embedweb

package cli

import (
	"embed"
	"io/fs"
)

//go:embed webassets/*
var webAssets embed.FS

func embeddedWebFS() (fs.FS, bool) {
	assets, err := fs.Sub(webAssets, "webassets")
	return assets, err == nil
}
