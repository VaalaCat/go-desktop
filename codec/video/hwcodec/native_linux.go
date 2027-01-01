//go:build linux && !android && (amd64 || arm64)

package hwcodec

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/vaapi"
	"github.com/VaalaCat/go-desktop/codec/video"
)

func probeNative(ctx context.Context, node string) ([]video.Capability, error) {
	return vaapi.ProbeNativeVideo(ctx, node)
}
func openNativeDecoder(ctx context.Context, node string, c video.DecoderConfig) (video.Decoder, error) {
	return vaapi.OpenNativeVideoDecoder(ctx, node, c)
}
func openNativeEncoder(ctx context.Context, node string, c video.EncoderConfig) (video.Encoder, error) {
	return vaapi.OpenNativeVideoEncoder(ctx, node, c)
}
