//go:build linux && !android

package x11

import (
	"context"

	"github.com/VaalaCat/go-desktop/frame"
)

func (d *captured) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return d.store.PixelSnapshot(ctx)
}
