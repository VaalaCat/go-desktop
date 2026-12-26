package server

import (
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	yard "github.com/tailscale/yardparty/rdp"
	"image"
)

type avcAdapter struct {
	ctx     context.Context
	encoder h264.Encoder
	size    image.Point
	pad     *frame.Buffer
	seq     uint64
}

func newAVCAdapter(ctx context.Context, factory h264.EncoderFactory, w, h int) (*avcAdapter, error) {
	size := image.Pt((w+15)&^15, (h+15)&^15)
	if w <= 0 || h <= 0 || size.X > 65535 || size.Y > 65535 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
		return nil, fmt.Errorf("rdp: unsupported AVC dimensions")
	}
	var pad *frame.Buffer
	var err error
	if size.X != w || size.Y != h {
		pad, err = frame.New(size.X, size.Y, 0)
		if err != nil {
			return nil, err
		}
	}
	enc, err := factory(ctx, size)
	if err != nil {
		if enc != nil {
			_ = enc.Close()
		}
		return nil, err
	}
	if enc == nil {
		return nil, fmt.Errorf("rdp: missing AVC encoder")
	}
	return &avcAdapter{ctx: ctx, encoder: enc, size: size, pad: pad}, nil
}
func (a *avcAdapter) Encode(f *yard.Frame, reset bool) ([]byte, error) {
	b := &frame.Buffer{Pix: f.Pix, Stride: f.Stride, Width: f.Width, Height: f.Height}
	if err := b.Validate(0); err != nil {
		return nil, err
	}
	if a.pad != nil {
		for y := 0; y < a.pad.Height; y++ {
			sy := min(y, b.Height-1)
			row := a.pad.Row(y, 0, a.pad.Width)
			copy(row, b.Row(sy, 0, b.Width))
			for x := b.Width; x < a.pad.Width; x++ {
				copy(row[x*4:x*4+4], row[(b.Width-1)*4:b.Width*4])
			}
		}
		b = a.pad
	}
	a.seq++
	au, err := a.encoder.Encode(a.ctx, frame.Frame{Buffer: b, Sequence: a.seq}, reset)
	if err == nil && reset {
		err = h264.ValidateStart(au)
	}
	return au, err
}
func (a *avcAdapter) Close() error { return a.encoder.Close() }
