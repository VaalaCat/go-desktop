//go:build !darwin && !(windows && (amd64 || arm64)) && !(linux && !android && (amd64 || arm64)) && !(js && wasm)

package hwcodec

import (
	"context"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

// This platform's pinned codec backend only exports CPU planes. Explicitly
// reject native output rather than hiding a CPU readback.
func SurfaceDecoderFactory(context.Context, image.Point) (h264.SurfaceDecoder, error) {
	return nil, fmt.Errorf("%w: hardware decoder has no native surface export", frame.ErrSurfaceUnavailable)
}
