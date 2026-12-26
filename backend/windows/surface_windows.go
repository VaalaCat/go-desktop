//go:build windows && (amd64 || arm64)

package windows

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func (d *captured) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	if s, ok := d.gpu.(frame.SurfaceSource); ok {
		return s.SnapshotSurface(ctx)
	}
	return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
}

func (d *captured) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if s, ok := d.gpu.(desktop.VisualSource); ok {
		return s.VisualSnapshot(ctx)
	}
	p, ch, e := d.PixelSnapshot(ctx)
	return p, frame.SurfaceFrame{}, ch, e
}

func (d *captured) SnapshotModesCoherent() bool {
	v, ok := d.gpu.(desktop.SnapshotSource)
	return ok && v.SnapshotModesCoherent()
}
func (d *captured) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	if v, ok := d.gpu.(desktop.SnapshotSource); ok {
		return v.SnapshotFrame(ctx, mode)
	}
	return desktop.ReadLegacySnapshot(ctx, d, mode)
}
