package rfb

import (
	"context"
	"errors"
	"fmt"

	"github.com/VaalaCat/go-desktop/frame"
)

// A captured CPU image is the authority for damage detection and repair. A
// native frame may be encoded only when it identifies that same capture. In
// particular engine CPU and surface sequence counters are independently
// remapped; equality of those counters alone cannot prove correspondence.
var errSurfaceCaptureMismatch = errors.New("rfb: matching native capture unavailable")

type adaptiveSurfaceVideo struct {
	source    frame.SurfaceSource
	codec     surfaceVideoEncoder
	maxPixels int
}

func (v *adaptiveSurfaceVideo) encode(ctx context.Context, pixels frame.PixelFrame, freshness <-chan struct{}) ([]byte, uint32, error) {
	if v.source == nil || pixels.Time.IsZero() || freshness == nil {
		return nil, 0, errSurfaceCaptureMismatch
	}
	f, changed, err := v.source.SnapshotSurface(ctx)
	// Release the capture before returning encoded bytes to the potentially
	// slow transport, including on all mismatch or device error paths.
	defer f.Close()
	if err != nil || f.Surface == nil || changed != freshness || !f.Time.Equal(pixels.Time) {
		return nil, 0, errSurfaceCaptureMismatch
	}
	desc, err := surfaceDescriptor(f, v.maxPixels)
	if err != nil || desc.Size != pixels.Buffer.Bounds().Size() {
		return nil, 0, fmt.Errorf("%w: invalid matching surface", errSurfaceCaptureMismatch)
	}
	return v.codec.encode(ctx, f, desc, false)
}

func (v *videoEncoder) encodePixels(ctx context.Context, pixels frame.PixelFrame, freshness <-chan struct{}) ([]byte, uint32, error) {
	if v.native == nil {
		return v.encode(ctx, pixels.Materialize())
	}
	data, flags, err := v.native.encode(ctx, pixels, freshness)
	if err == nil {
		v.active = true
	}
	return data, flags, err
}
