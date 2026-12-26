//go:build windows

package windows

import (
	"context"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func (d *captured) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	if d.gpu != nil {
		if p, ok := d.gpu.(desktop.PixelSource); ok {
			return p.PixelSnapshot(ctx)
		}
		f, ch, e := d.gpu.Snapshot(ctx)
		return frame.AsPixelFrame(f), ch, e
	}
	if d.cpu != nil {
		return d.cpu.PixelSnapshot(ctx)
	}
	return d.store.PixelSnapshot(ctx)
}
