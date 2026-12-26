//go:build darwin

package hwcodec

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/video"
)

func probeNative(ctx context.Context, _ string) ([]video.Capability, error) {
	return hwcodec.ProbeDarwinNativeVideo(ctx)
}
func openNativeDecoder(ctx context.Context, _ string, c video.DecoderConfig) (video.Decoder, error) {
	return hwcodec.OpenDarwinNativeVideoDecoder(ctx, c)
}
func openNativeEncoder(ctx context.Context, _ string, c video.EncoderConfig) (video.Encoder, error) {
	return hwcodec.OpenDarwinNativeVideoEncoder(ctx, c)
}
