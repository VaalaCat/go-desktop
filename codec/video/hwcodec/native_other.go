//go:build android || (!linux && !darwin && !windows) || (!amd64 && !arm64)

package hwcodec

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/video"
)

func probeNative(ctx context.Context, node string) ([]video.Capability, error) { return nil, nil }
func openNativeDecoder(ctx context.Context, node string, c video.DecoderConfig) (video.Decoder, error) {
	return nil, video.ErrUnsupported
}
func openNativeEncoder(ctx context.Context, node string, c video.EncoderConfig) (video.Encoder, error) {
	return nil, video.ErrUnsupported
}
