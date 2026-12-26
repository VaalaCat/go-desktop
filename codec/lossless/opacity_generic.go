//go:build !amd64 || purego

package lossless

import (
	"github.com/VaalaCat/go-desktop/frame"
	"image"
)

func opaqueFlatNative(src frame.PixelReader, r image.Rectangle) (bool, bool) { return false, false }
