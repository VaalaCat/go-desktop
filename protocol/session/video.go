package session

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"sync"
)

// VideoDecoder is the opt-in native decoder/renderer boundary for the encoded
// peer stream. It owns only the decoder context; returned Surface leases are
// independently owned by callers and never serialized over the wire.
type VideoDecoder struct {
	Factory h264.SurfaceDecoderFactory
	mu      sync.Mutex
	d       h264.SurfaceDecoder
	size    image.Point
	seq     uint64
}

func (v *VideoDecoder) reset() error {
	var e error
	if v.d != nil {
		e = v.d.Close()
		v.d = nil
	}
	v.seq = 0
	v.size = image.Point{}
	return e
}
func (v *VideoDecoder) Close() error { v.mu.Lock(); defer v.mu.Unlock(); return v.reset() }
func (v *VideoDecoder) Decode(ctx context.Context, p VideoPacket) (frame.SurfaceFrame, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.Factory == nil {
		return frame.SurfaceFrame{}, frame.ErrSurfaceUnavailable
	}
	if p.Sequence == 0 || p.Size.X <= 0 || p.Size.Y <= 0 || int64(p.Size.X)*int64(p.Size.Y) > frame.DefaultMaxPixels || len(p.AnnexB) == 0 || len(p.AnnexB) > MaxVideoBytes {
		return frame.SurfaceFrame{}, ErrProtocol
	}
	if p.Reset {
		if e := h264.ValidateStart(p.AnnexB); e != nil {
			return frame.SurfaceFrame{}, e
		}
		if e := v.reset(); e != nil {
			return frame.SurfaceFrame{}, e
		}
		d, e := v.Factory(ctx, p.Size)
		if e != nil {
			return frame.SurfaceFrame{}, e
		}
		if d == nil {
			return frame.SurfaceFrame{}, frame.ErrSurfaceUnavailable
		}
		v.d = d
		v.size = p.Size
	} else if v.d == nil || v.size != p.Size || p.Sequence <= v.seq {
		return frame.SurfaceFrame{}, fmt.Errorf("session: native decoder requires reset context")
	}
	f, e := v.d.DecodeSurface(ctx, p.AnnexB)
	if e != nil {
		f.Close()
		v.reset()
		return frame.SurfaceFrame{}, e
	}
	desc, e := f.Surface.Desc()
	if e != nil || desc.Size != p.Size {
		f.Close()
		v.reset()
		return frame.SurfaceFrame{}, fmt.Errorf("session: native decoder returned incompatible size")
	}
	f.Sequence = p.Sequence
	v.seq = p.Sequence
	return f, nil
}

// DecodedVisual owns an immutable CPU frame, a native GPU lease, or both for ROI.
// The caller owns Surface (when present), and keeps it through GPU completion.
type DecodedVisual struct {
	Mode    VisualMode
	Frame   frame.Frame
	Surface frame.SurfaceFrame
	Region  image.Rectangle
	Reset   bool
}

func (v DecodedVisual) Close() error { return v.Surface.Close() }

// VisualDecoder is an optional Go-native renderer adapter. It closes the
// lossy decode context at exact repair and never reuses its pixels as an
// exact baseline. The caller still owns renderer/import and the transport.
type VisualDecoder struct {
	Factory h264.SurfaceDecoderFactory
	mu      sync.Mutex
	video   VideoDecoder
}

func (d *VisualDecoder) Decode(ctx context.Context, v VisualUpdate) (DecodedVisual, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch v.Mode {
	case VisualLossless:
		if v.Frame.Buffer == nil {
			return DecodedVisual{}, ErrFramePayload
		}
		if err := d.video.Close(); err != nil {
			return DecodedVisual{}, err
		}
		return DecodedVisual{Mode: v.Mode, Frame: v.Frame, Reset: v.Reset}, nil
	case VisualH264, VisualRegion:
		if v.Mode == VisualRegion && (v.Frame.Buffer == nil || !v.Region.In(v.Frame.Buffer.Bounds()) || v.Region.Size() != v.Video.Size) {
			return DecodedVisual{}, ErrProtocol
		}
		d.video.Factory = d.Factory
		f, err := d.video.Decode(ctx, v.Video)
		if err != nil {
			return DecodedVisual{}, err
		}
		return DecodedVisual{Mode: v.Mode, Frame: v.Frame, Region: v.Region, Surface: f, Reset: v.Reset}, nil
	default:
		return DecodedVisual{}, ErrProtocol
	}
}
func (d *VisualDecoder) Close() error { d.mu.Lock(); defer d.mu.Unlock(); return d.video.Close() }
