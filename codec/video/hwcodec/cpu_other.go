//go:build !android && (!windows || (!amd64 && !arm64))

package hwcodec

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/video"
)

func openPlatformCPUDecoder(context.Context, video.DecoderConfig) (video.Decoder, bool, error) {
	return nil, false, nil
}

func probePlatformCPUDecoder(context.Context) ([]video.Capability, error) { return nil, nil }
