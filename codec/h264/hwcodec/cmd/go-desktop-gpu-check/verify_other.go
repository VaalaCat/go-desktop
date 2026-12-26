//go:build !(windows && (amd64 || arm64))

package main

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
)

func verifyH264Pictures(ctx context.Context, size image.Point, packets [][]byte) ([]*frame.Buffer, bool, error) {
	d, e := hwcodec.DecoderFactory(ctx, size)
	if e != nil {
		return nil, false, e
	}
	defer d.Close()
	out := make([]*frame.Buffer, 0, len(packets))
	for _, packet := range packets {
		b, e := d.Decode(ctx, packet)
		if e != nil {
			return nil, false, e
		}
		out = append(out, b)
	}
	return out, false, nil
}
