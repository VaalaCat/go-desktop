package desktop

import (
	"context"

	"github.com/VaalaCat/go-desktop/frame"
)

// SnapshotSource is optional. It returns a representation-selected snapshot
// and can explicitly guarantee that CPU/native/paired requests refer to one
// sequence domain. Legacy providers remain valid without this interface.
type SnapshotSource interface {
	SnapshotFrame(context.Context, frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error)
	SnapshotModesCoherent() bool
}

// ReadSnapshot is the common representation-selecting capture entry point.
// It adapts the stable Source/PixelSource/SurfaceSource/VisualSource APIs,
// without altering legacy sequence semantics. Native mode never silently
// falls back to CPU. Paired mode can return CPU-only if a native surface is
// unavailable; any native representation belongs to the exact same image.
func ReadSnapshot(ctx context.Context, source Source, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	if source == nil {
		return frame.Snapshot{}, nil, frame.ErrIncoherentSnapshot
	}
	if mode > frame.SnapshotPaired {
		return frame.Snapshot{}, nil, frame.ErrIncoherentSnapshot
	}
	if v, ok := source.(SnapshotSource); ok {
		snap, ch, e := v.SnapshotFrame(ctx, mode)
		if e != nil {
			snap.Close()
			return frame.Snapshot{}, ch, e
		}
		if (mode == frame.SnapshotCPU && snap.Pixels == nil) || (mode == frame.SnapshotNative && snap.Surface == nil) || (mode == frame.SnapshotPaired && snap.Pixels == nil) {
			snap.Close()
			return frame.Snapshot{}, ch, frame.ErrIncoherentSnapshot
		}
		return snap, ch, nil
	}
	return ReadLegacySnapshot(ctx, source, mode)
}

// ReadLegacySnapshot adapts the original provider interfaces for backends
// implementing SnapshotSource without recursively invoking themselves.
func ReadLegacySnapshot(ctx context.Context, source Source, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	var p frame.PixelFrame
	var s frame.SurfaceFrame
	var ch <-chan struct{}
	var e error
	switch mode {
	case frame.SnapshotCPU:
		p, ch, e = ReadPixels(ctx, source)
	case frame.SnapshotNative:
		native, ok := source.(frame.SurfaceSource)
		if !ok {
			return frame.Snapshot{}, nil, frame.ErrSurfaceUnavailable
		}
		s, ch, e = native.SnapshotSurface(ctx)
	case frame.SnapshotPaired:
		p, s, ch, e = ReadVisual(ctx, source)
	default:
		return frame.Snapshot{}, nil, frame.ErrIncoherentSnapshot
	}
	if e != nil {
		s.Close()
		return frame.Snapshot{}, ch, e
	}
	snap, e := frame.NewSnapshot(p, s)
	if e != nil {
		s.Close()
		return frame.Snapshot{}, ch, e
	}
	return snap, ch, nil
}
