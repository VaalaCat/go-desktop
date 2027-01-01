//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"

	win "github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/video"
	hw "github.com/shibukawa/hwmediacodec"
)

func probeNative(ctx context.Context, _ string) ([]video.Capability, error) {
	return win.ProbeMFNativeVideo(ctx)
}
func openNativeDecoder(ctx context.Context, _ string, c video.DecoderConfig) (video.Decoder, error) {
	return win.OpenMFNativeDecoder(ctx, c)
}
func openNativeEncoder(ctx context.Context, _ string, c video.EncoderConfig) (video.Encoder, error) {
	return win.OpenMFNativeEncoder(ctx, c)
}

func openPlatformCPUDecoder(ctx context.Context, c video.DecoderConfig) (video.Decoder, bool, error) {
	if c.Size.X <= 0 || c.Size.Y <= 0 {
		return nil, false, nil
	}
	// Preserve alternate hardware decoders chosen by the existing generic
	// provider (e.g. NVDEC). Only replace the Media Foundation CPU mode.
	hc, e := codecFor(c.Codec)
	if e != nil {
		return nil, false, nil
	}
	caps, e := hw.Probe(ctx)
	if e == nil {
		for _, cap := range caps {
			if cap.Hardware && cap.Codec == hc && cap.Direction == hw.Decode && cap.Backend != "mediafoundation" {
				return nil, false, nil
			}
		}
	}
	d, e := win.OpenMFVideoCPUDecoder(ctx, c)
	if e != nil {
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		// A pre-stream failure can select the existing hardware provider.
		return nil, false, nil
	}
	return d, true, nil
}

// ProbeNativeDecoderSize is a targeted diagnostic of the actual test geometry.
// It returns the negotiation error rather than dropping it from the capability
// list, so a driver-specific rejection remains actionable.
func (p Provider) ProbeNativeDecoderSize(ctx context.Context, c video.DecoderConfig) error {
	c.Native = true
	d, e := win.OpenMFNativeDecoder(ctx, c)
	if e != nil {
		return e
	}
	return d.Close()
}

func probePlatformCPUDecoder(context.Context) ([]video.Capability, error) { return nil, nil }
