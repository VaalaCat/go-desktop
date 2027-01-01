//go:build !darwin && !(windows && (amd64 || arm64)) && !(linux && !android && (amd64 || arm64))

package hwcodec

import (
	"context"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

// SurfaceEncoderFactory explicitly rejects native input where the native
// backend only accepts CPU memory. No hidden readback fallback.
func SurfaceEncoderFactory(Options) h264.SurfaceEncoderFactory {
	return func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
		return nil, fmt.Errorf("%w: no native encoder input adapter", frame.ErrSurfaceUnavailable)
	}
}

func SurfaceRegionEncoderFactory(Options) h264.SurfaceRegionEncoderFactory {
	return func(context.Context, image.Point, image.Rectangle) (h264.SurfaceEncoder, error) {
		return nil, fmt.Errorf("%w: no native region encoder", frame.ErrSurfaceUnavailable)
	}
}
