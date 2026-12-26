//go:build !js || !wasm

package webcodec

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/video"
)

func (*Provider) Probe(ctx context.Context) ([]video.Capability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, video.ErrUnsupported
}
func (*Provider) OpenDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, video.ErrUnsupported
}
func (*Provider) OpenEncoder(ctx context.Context, c video.EncoderConfig) (video.Encoder, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, video.ErrUnsupported
}
