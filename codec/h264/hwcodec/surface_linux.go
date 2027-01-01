//go:build linux && !android && (amd64 || arm64)

package hwcodec

import (
	"context"
	"image"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/vaapi"
)

func SurfaceEncoderFactory(o Options) h264.SurfaceEncoderFactory {
	return vaapi.DirectSurfaceEncoderFactory(vaapi.EncoderOptions{FPS: o.FPS, Bitrate: o.Bitrate, KeyframeInterval: o.KeyframeInterval})
}
func SurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	return vaapi.DirectSurfaceDecoderFactory(ctx, size)
}

func SurfaceRegionEncoderFactory(o Options) h264.SurfaceRegionEncoderFactory {
	return vaapi.DirectSurfaceRegionEncoderFactory(vaapi.EncoderOptions{FPS: o.FPS, Bitrate: o.Bitrate, KeyframeInterval: o.KeyframeInterval})
}
