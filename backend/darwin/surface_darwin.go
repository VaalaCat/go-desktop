//go:build darwin && !ios

package darwin

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// SnapshotSurface retains a surface from the same selected display used for
// input, clipboard and cursor. Other capture modes explicitly reject it.
func (d *captured) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	if !d.nativeSurfaces {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	if s, ok := d.stream.(frame.SurfaceSource); ok {
		return s.SnapshotSurface(ctx)
	}
	return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
}

func (d *captured) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if d.nativeSurfaces {
		if s, ok := d.stream.(desktop.VisualSource); ok {
			return s.VisualSnapshot(ctx)
		}
	}
	p, ch, e := d.PixelSnapshot(ctx)
	return p, frame.SurfaceFrame{}, ch, e
}

func (d *captured) SnapshotModesCoherent() bool {
	v, ok := d.stream.(desktop.SnapshotSource)
	return d.nativeSurfaces && ok && v.SnapshotModesCoherent()
}
func (d *captured) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	if d.nativeSurfaces {
		if v, ok := d.stream.(desktop.SnapshotSource); ok {
			return v.SnapshotFrame(ctx, mode)
		}
	}
	return desktop.ReadLegacySnapshot(ctx, d, mode)
}
