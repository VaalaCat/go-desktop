//go:build darwin && !ios

package darwin

import (
	"context"

	"github.com/VaalaCat/go-desktop/frame"
)

func (d *captured) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return d.stream.PixelSnapshot(ctx)
}
