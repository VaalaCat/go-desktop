package server

import (
	"bytes"
	"context"
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	yard "github.com/tailscale/yardparty/rdp"
)

const maxAVC444Pair = 16 << 20

// avc444Adapter packs the two defined 420 views of one full-range BT.709
// 444 picture. Both pictures enter the SAME stateful encoder in order.
type avc444Adapter struct {
	ctx     context.Context
	encoder h264.YCbCrEncoder
	visible image.Point
	packer  avc444Packer
}

type avc444Packer struct {
	main, aux *image.YCbCr
	v2        bool
}

func newAVC444Packer(w, h int, v2 bool) (avc444Packer, error) {
	if w <= 0 || h <= 0 || w > 32766 || h > 32766 {
		return avc444Packer{}, fmt.Errorf("rdp: invalid AVC444 dimensions")
	}
	align := 16
	if v2 {
		align = 32
	}
	size := image.Pt((w+align-1)&^(align-1), (h+15)&^15)
	if size.X > 32766 || size.Y > 32766 || int64(size.X)*int64(size.Y) > frame.DefaultMaxPixels {
		return avc444Packer{}, fmt.Errorf("rdp: unsupported AVC444 coded dimensions")
	}
	rect := image.Rectangle{Max: size}
	return avc444Packer{main: image.NewYCbCr(rect, image.YCbCrSubsampleRatio420), aux: image.NewYCbCr(rect, image.YCbCrSubsampleRatio420), v2: v2}, nil
}

func rgbTo709(b, g, r byte) (byte, byte, byte) {
	R, G, B := int(r), int(g), int(b)
	clamp := func(v int) byte { return byte(min(255, max(0, v))) }
	y := (13933*R + 46871*G + 4732*B + 32768) >> 16
	u := (-7509*R - 25259*G + 32768*B + (128 << 16) + 32768) >> 16
	v := (32768*R - 29763*G - 3005*B + (128 << 16) + 32768) >> 16
	return clamp(y), clamp(u), clamp(v)
}

// Pack follows MS-RDPEGFX 3.3.8.3.2/.3. The main chroma samples are the
// 2x2 average; the auxiliary picture preserves the other three chroma
// samples. Odd visible dimensions and unused coded pixels replicate edges.
func (p *avc444Packer) Pack(b *frame.Buffer) error {
	if err := b.Validate(0); err != nil {
		return err
	}
	w, h := p.main.Rect.Dx(), p.main.Rect.Dy()
	if b.Width > w || b.Height > h {
		return fmt.Errorf("rdp: AVC444 frame exceeds coded dimensions")
	}
	main, aux := p.main, p.aux
	for y := 0; y < h; y += 2 {
		r0, r1 := b.Row(min(y, b.Height-1), 0, b.Width), b.Row(min(y+1, b.Height-1), 0, b.Width)
		for x := 0; x < w; x += 2 {
			x0, x1 := 4*min(x, b.Width-1), 4*min(x+1, b.Width-1)
			ya, ua, va := rgbTo709(r0[x0], r0[x0+1], r0[x0+2])
			yb, ub, vb := rgbTo709(r0[x1], r0[x1+1], r0[x1+2])
			yc, uc, vc := rgbTo709(r1[x0], r1[x0+1], r1[x0+2])
			yd, ud, vd := rgbTo709(r1[x1], r1[x1+1], r1[x1+2])
			yi := y*main.YStride + x
			main.Y[yi], main.Y[yi+1], main.Y[yi+main.YStride], main.Y[yi+main.YStride+1] = ya, yb, yc, yd
			ci := (y/2)*main.CStride + x/2
			main.Cb[ci] = byte((int(ua) + int(ub) + int(uc) + int(ud)) / 4)
			main.Cr[ci] = byte((int(va) + int(vb) + int(vc) + int(vd)) / 4)
			if !p.v2 {
				// Auxiliary Y: U and V of odd rows in alternating 8-line bands.
				row := (y/16)*16 + (y%16)/2
				a0, a1 := row*aux.YStride+x, (row+8)*aux.YStride+x
				aux.Y[a0], aux.Y[a0+1], aux.Y[a1], aux.Y[a1+1] = uc, ud, vc, vd
				aux.Cb[ci], aux.Cr[ci] = ub, vb
			} else {
				// Auxiliary Y: U/V from odd columns, separated by coded W/2.
				a0 := y*aux.YStride + x/2
				a1 := a0 + aux.YStride
				aux.Y[a0], aux.Y[a0+w/2] = ub, vb
				aux.Y[a1], aux.Y[a1+w/2] = ud, vd
				// Even columns on odd rows, split by x modulo 4.
				j := (y/2)*aux.CStride + x/4
				dst := aux.Cb
				if x%4 == 2 {
					dst = aux.Cr
				}
				dst[j], dst[j+w/4] = uc, vc
			}
		}
	}
	return nil
}

func newAVC444Adapter(ctx context.Context, factory h264.YCbCrEncoderFactory, w, h int, v2 bool) (*avc444Adapter, error) {
	p, err := newAVC444Packer(w, h, v2)
	if err != nil {
		return nil, err
	}
	enc, err := factory(ctx, p.main.Rect.Size())
	if err != nil {
		if enc != nil {
			_ = enc.Close()
		}
		return nil, err
	}
	if enc == nil {
		return nil, fmt.Errorf("rdp: missing AVC444 encoder")
	}
	return &avc444Adapter{ctx: ctx, encoder: enc, visible: image.Pt(w, h), packer: p}, nil
}
func (a *avc444Adapter) EncodePair(f *yard.Frame, reset bool) ([]byte, []byte, error) {
	if f == nil || image.Pt(f.Width, f.Height) != a.visible {
		return nil, nil, fmt.Errorf("rdp: mismatched AVC444 visible size")
	}
	if err := a.ctx.Err(); err != nil {
		return nil, nil, err
	}
	b := &frame.Buffer{Width: f.Width, Height: f.Height, Stride: f.Stride, Pix: f.Pix}
	if err := a.packer.Pack(b); err != nil {
		return nil, nil, err
	}
	main, err := a.encoder.EncodeYCbCr(a.ctx, a.packer.main, reset)
	if err != nil {
		return nil, nil, err
	}
	if len(main) == 0 || len(main) > maxAVC444Pair {
		return nil, nil, fmt.Errorf("rdp: invalid AVC444 luma access unit")
	}
	if reset {
		if err = h264.ValidateStart(main); err != nil {
			return nil, nil, err
		}
	}
	// Factory contract may lend its compressed buffer until next encode.
	main = bytes.Clone(main)
	if err = a.ctx.Err(); err != nil {
		return nil, nil, err
	}
	aux, err := a.encoder.EncodeYCbCr(a.ctx, a.packer.aux, false)
	if err != nil {
		return nil, nil, err
	}
	if len(aux) == 0 || len(aux) > maxAVC444Pair-len(main) {
		return nil, nil, fmt.Errorf("rdp: invalid AVC444 chroma access unit")
	}
	if err = a.ctx.Err(); err != nil {
		return nil, nil, err
	}
	return main, aux, nil
}
func (a *avc444Adapter) Close() error { return a.encoder.Close() }
