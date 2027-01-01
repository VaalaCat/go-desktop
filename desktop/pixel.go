package desktop

import (
	"context"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// PixelSource is an optional fast path for row-based encoders and viewers.
// Its snapshot sequence and notifications must be exactly those of Snapshot;
// the only difference is that contiguous materialization can be deferred.
type PixelSource interface {
	PixelSnapshot(context.Context) (frame.PixelFrame, <-chan struct{}, error)
}

// OutputSizer changes the transmitted presentation without changing the native
// display. A percentage of 100 applies no percentage reduction; each zero
// maximum dimension is unlimited.
type OutputSizer interface {
	SetOutputSize(ctx context.Context, percent int, maxSize image.Point) error
}

// AdaptiveOutputSizer exposes a per-view network scale independent of the
// caller's OutputSizer dimensions. A value of 100 restores the user's chosen
// resolution, not necessarily the source resolution. Implementations must
// preserve input mapping, cursor mapping and source display mode.
type AdaptiveOutputSizer interface {
	SetAdaptiveOutputScale(ctx context.Context, percent int) error
}

// ColorDepthSetter changes the color depth of the transmitted view, not the source.
type ColorDepthSetter interface {
	SetColorDepth(ctx context.Context, depth frame.ColorDepth) error
}

// ReadPixels uses the optional immutable pixel view, or adapts a conventional
// Source without allocating another pixel buffer.
func ReadPixels(ctx context.Context, source Source) (frame.PixelFrame, <-chan struct{}, error) {
	if s, ok := source.(PixelSource); ok {
		return s.PixelSnapshot(ctx)
	}
	f, ch, err := source.Snapshot(ctx)
	if err != nil {
		return frame.PixelFrame{}, ch, err
	}
	return frame.AsPixelFrame(f), ch, nil
}

// WaitNextPixels waits for a source sequence strictly newer than after.
// Snapshot intentionally returns the most recently captured image, which may
// be old on a stationary desktop. This helper is for consumers that require
// an actual new image; context timeout returns an error, never old pixels.
// With no change channel, wait only for cancellation (a static source).
func WaitNextPixels(ctx context.Context, source Source, after uint64) (frame.PixelFrame, <-chan struct{}, error) {
	for {
		f, ch, err := ReadPixels(ctx, source)
		if err != nil {
			return frame.PixelFrame{}, nil, err
		}
		if f.Sequence > after {
			return f, ch, nil
		}
		select {
		case <-ctx.Done():
			return frame.PixelFrame{}, nil, ctx.Err()
		case <-ch:
		}
	}
}

// VisualSource is an optional coherent paired CPU/native snapshot. Its
// producer retains the exact acquisition's native lease while making or
// borrowing immutable CPU pixels. A zero Surface means exact-only support.
// The caller owns the lease. CPU and native sequence/timestamp identify the
// same acquisition; the change channel describes that acquisition's staleness.
type VisualSource interface {
	VisualSnapshot(context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error)
}

// ReadVisual uses a paired producer where available. For older sources it
// accepts a separately sampled native texture only with a common freshness
// channel and timestamp, never by coincidentally equal sequence numbers.
// On a mismatch the CPU snapshot remains usable and native video is skipped.
func ReadVisual(ctx context.Context, source Source) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if v, ok := source.(VisualSource); ok {
		p, s, ch, err := v.VisualSnapshot(ctx)
		if err != nil {
			s.Close()
			return p, frame.SurfaceFrame{}, ch, err
		}
		if s.Surface != nil {
			desc, e := s.Surface.Desc()
			if e != nil || p.Buffer == nil || p.Time.IsZero() || !p.Time.Equal(s.Time) || s.Sequence != p.Sequence || desc.Size != p.Buffer.Bounds().Size() {
				s.Close()
				s = frame.SurfaceFrame{}
			}
		}
		return p, s, ch, nil
	}
	p, ch, err := ReadPixels(ctx, source)
	if err != nil {
		return p, frame.SurfaceFrame{}, ch, err
	}
	if v, ok := source.(frame.SurfaceSource); ok && p.Buffer != nil && !p.Time.IsZero() && ch != nil {
		s, sc, e := v.SnapshotSurface(ctx)
		if e == nil && s.Surface != nil && sc == ch && s.Time.Equal(p.Time) {
			desc, e := s.Surface.Desc()
			if e == nil && desc.Size == p.Buffer.Bounds().Size() {
				s.Sequence = p.Sequence
				s.DamageBase, s.Damage, s.DamageTrail = p.DamageBase, p.Damage, p.DamageTrail
				return p, s, ch, nil
			}
		}
		s.Close()
	}
	return p, frame.SurfaceFrame{}, ch, nil
}
