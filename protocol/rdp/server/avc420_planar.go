package server

import (
	"context"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

// AVC420FromYCbCr adapts an encoder accepting raw 8-bit 4:2:0 samples to
// RDP's full-range BT.709 convention. Generic BGRA video factories may
// instead select a limited-range or BT.601 matrix; this adapter makes the
// conversion explicit and preserves samples in the provided encoder.
func AVC420FromYCbCr(factory h264.YCbCrEncoderFactory) h264.EncoderFactory {
	if factory == nil {
		return nil
	}
	return func(ctx context.Context, size image.Point) (h264.Encoder, error) {
		if size.X <= 0 || size.Y <= 0 || size.X%2 != 0 || size.Y%2 != 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
			return nil, fmt.Errorf("rdp: invalid AVC420 planar size")
		}
		e, err := factory(ctx, size)
		if err != nil {
			if e != nil {
				_ = e.Close()
			}
			return nil, err
		}
		if e == nil {
			return nil, fmt.Errorf("rdp: missing AVC420 planar encoder")
		}
		return &avc420Planar{encoder: e, planes: image.NewYCbCr(image.Rectangle{Max: size}, image.YCbCrSubsampleRatio420)}, nil
	}
}

type avc420Planar struct {
	encoder h264.YCbCrEncoder
	planes  *image.YCbCr
}

func (a *avc420Planar) Encode(ctx context.Context, f frame.Frame, reset bool) ([]byte, error) {
	b := f.Buffer
	if err := b.Validate(0); err != nil {
		return nil, err
	}
	p := a.planes
	if b.Bounds() != p.Rect {
		return nil, fmt.Errorf("rdp: mismatched AVC420 planar size")
	}
	for y := 0; y < b.Height; y += 2 {
		r0, r1 := b.Row(y, 0, b.Width), b.Row(y+1, 0, b.Width)
		for x := 0; x < b.Width; x += 2 {
			i, j := 4*x, 4*(x+1)
			ya, ua, va := rgbTo709(r0[i], r0[i+1], r0[i+2])
			yb, ub, vb := rgbTo709(r0[j], r0[j+1], r0[j+2])
			yc, uc, vc := rgbTo709(r1[i], r1[i+1], r1[i+2])
			yd, ud, vd := rgbTo709(r1[j], r1[j+1], r1[j+2])
			yi, ci := y*p.YStride+x, (y/2)*p.CStride+x/2
			p.Y[yi], p.Y[yi+1], p.Y[yi+p.YStride], p.Y[yi+p.YStride+1] = ya, yb, yc, yd
			p.Cb[ci] = byte((int(ua) + int(ub) + int(uc) + int(ud)) / 4)
			p.Cr[ci] = byte((int(va) + int(vb) + int(vc) + int(vd)) / 4)
		}
	}
	return a.encoder.EncodeYCbCr(ctx, p, reset)
}
func (a *avc420Planar) Close() error { return a.encoder.Close() }
