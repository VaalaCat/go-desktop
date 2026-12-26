//go:build !(windows && (amd64 || arm64))

package hwcodec

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"image"
)

func DecoderFactory(ctx context.Context, size image.Point) (h264.Decoder, error) {
	return defaultDecoderFactory(ctx, size)
}
