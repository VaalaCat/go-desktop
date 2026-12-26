package client

import (
	"context"
	"errors"
	"image"
	"net"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	grdp "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
)

const maxVideoAU = 16 << 20

// GFXVideoUpdates counts successfully decoded H.264 pictures actually
// consumed by the GFX pipeline, including separate AVC444 component pictures.
// It is not a displayed-frame count: zero can mean a negotiated lossless
// instead of video path, or no AVC updates yet.
func (c *Client) GFXVideoUpdates() uint64 { return c.gfxVideoUpdates.Load() }

func (c *Client) videoOptions(ctx context.Context, cfg ClientConfig) grdp.GFXOptions {
	var opts grdp.GFXOptions
	if cfg.H264Decoder != nil {
		opts.H264 = func() (grdp.VideoDecoder, error) {
			call, cancel := context.WithTimeout(ctx, cfg.Timeout)
			defer cancel()
			if err := call.Err(); err != nil {
				return nil, err
			}
			d, e := cfg.H264Decoder(call)
			if e != nil {
				if d != nil {
					_ = d.Close()
				}
				return nil, e
			}
			if d == nil {
				return nil, errors.New("rdp: H264 factory returned nil decoder")
			}
			return &videoDecoder{ctx: ctx, timeout: cfg.Timeout, decoder: d, count: func() { c.gfxVideoUpdates.Add(1) }}, nil
		}
	}
	return opts
}

type videoDecoder struct {
	ctx     context.Context
	timeout time.Duration
	decoder h264.YCbCrDecoder
	count   func()
}

func (d *videoDecoder) Decode(data []byte) (*image.YCbCr, error) {
	if d.decoder == nil {
		return nil, net.ErrClosed
	}
	if len(data) == 0 || len(data) > maxVideoAU {
		return nil, errors.New("rdp: invalid H264 access unit length")
	}
	ctx, cancel := context.WithTimeout(d.ctx, d.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, e := d.decoder.Decode(ctx, data)
	if e != nil || p == nil {
		return p, e
	}
	if e = validateYCbCr(p); e != nil {
		return nil, e
	}
	if d.count != nil {
		d.count()
	}
	return p, nil
}
func (d *videoDecoder) Close() error {
	if d.decoder == nil {
		return nil
	}
	e := d.decoder.Close()
	d.decoder = nil
	return e
}

// Check dimensions and all plane slices with division before multiplying,
// guarding both accidental adapter errors and attacker-controlled SPS sizes.
func validateYCbCr(p *image.YCbCr) error {
	if p.Rect.Min != (image.Point{}) || p.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		return errors.New("rdp: decoder must return origin-zero YCbCr420")
	}
	w, h := p.Rect.Dx(), p.Rect.Dy()
	if w <= 0 || h <= 0 || w > 32766 || h > 32766 || int64(w)*int64(h) > frame.DefaultMaxPixels {
		return errors.New("rdp: invalid decoded video dimensions")
	}
	valid := func(buf []byte, stride, width, height int) bool {
		return stride >= width && len(buf) >= width && (height == 1 || stride <= (len(buf)-width)/(height-1))
	}
	cw, ch := (w+1)/2, (h+1)/2
	if !valid(p.Y, p.YStride, w, h) || !valid(p.Cb, p.CStride, cw, ch) || !valid(p.Cr, p.CStride, cw, ch) {
		return errors.New("rdp: invalid decoded video plane layout")
	}
	return nil
}
