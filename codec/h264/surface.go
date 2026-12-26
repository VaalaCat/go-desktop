package h264

import (
	"context"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// SurfaceDecoder is the optional no-readback decoder interface. A caller
// owns each returned native surface until Close, including while its
// renderer's asynchronous work is pending. Unsupported native export must
// be reported as an error, never implemented as a CPU texture upload.
type SurfaceDecoder interface {
	DecodeSurface(context.Context, []byte) (frame.SurfaceFrame, error)
	Close() error
}

// SurfaceEncoder consumes native resources without a CPU pixel readback.
// EncodeSurface borrows the supplied lease for the duration of the call;
// implementations must keep a retained reference until their hardware has
// finished reading the resource. Input must be a compatible native kind,
// device and format; incompatible input reports frame.ErrSurfaceUnavailable.
type SurfaceEncoder interface {
	EncodeSurface(context.Context, frame.SurfaceFrame, bool) ([]byte, error)
	Close() error
}

type SurfaceDecoderFactory func(context.Context, image.Point) (SurfaceDecoder, error)
type SurfaceEncoderFactory func(context.Context, image.Point) (SurfaceEncoder, error)

// SurfaceRegionEncoderFactory creates a no-CPU-readback encoder for a fixed
// even-aligned rectangle of a larger native surface. The returned encoder's
// EncodeSurface consumes the *full source acquisition*, not a cropped CPU
// frame; its H264 output has roi.Size(). Implementations must finish GPU reads
// before releasing the input lease. Unsupported native crop returns
// ErrSurfaceUnavailable, never silently uploads CPU pixels.
type SurfaceRegionEncoderFactory func(context.Context, image.Point, image.Rectangle) (SurfaceEncoder, error)

// ValidateRegionGeometry validates an even, within-source H264 4:2:0 crop.
func ValidateRegionGeometry(source image.Point, roi image.Rectangle) error {
	if source.X <= 0 || source.Y <= 0 || source.X > 65535 || source.Y > 65535 ||
		int64(source.X)*int64(source.Y) > frame.DefaultMaxPixels ||
		roi.Empty() || !roi.In(image.Rectangle{Max: source}) ||
		roi.Min.X%2 != 0 || roi.Min.Y%2 != 0 || roi.Dx()%2 != 0 || roi.Dy()%2 != 0 {
		return frame.ErrSurfaceUnavailable
	}
	return nil
}
