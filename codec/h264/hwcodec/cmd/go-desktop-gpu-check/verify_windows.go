//go:build windows && (amd64 || arm64)

package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	"image"
)

func verifyH264Pictures(ctx context.Context, size image.Point, packets [][]byte) ([]*frame.Buffer, bool, error) {
	d, e := hwcodec.OpenMFVideoCPUDecoder(ctx, video.DecoderConfig{Codec: media.H264, Size: size})
	if e != nil {
		return nil, false, e
	}
	defer d.Close()
	return verifyVideoBatch(ctx, d, size, packets)
}
