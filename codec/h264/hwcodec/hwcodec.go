// Package hwcodec is the opt-in hardware-only adapter for go-desktop H264.
// Kept in a separate module so core, browser, and WASI builds never import
// native codec loaders. Current input/output is CPU BGRA; NOT zero copy.
package hwcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	hw "github.com/shibukawa/hwmediacodec"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
	"image"
	"io"
	"math"
	"time"
)

type Options struct {
	FPS              float64
	Bitrate          int
	KeyframeInterval int
}

func Probe(ctx context.Context) ([]hw.Capability, error) { return hw.Probe(ctx) }
func EncoderFactory(o Options) h264.EncoderFactory {
	if o.FPS == 0 {
		o.FPS = 30
	}
	if o.Bitrate == 0 {
		o.Bitrate = 4_000_000
	}
	if o.KeyframeInterval == 0 {
		o.KeyframeInterval = 60
	}
	return func(ctx context.Context, size image.Point) (h264.Encoder, error) {
		if o.FPS <= 0 || o.FPS > 120 || math.IsNaN(o.FPS) || o.Bitrate <= 0 || o.KeyframeInterval < 1 {
			return nil, fmt.Errorf("hwcodec: invalid settings")
		}
		if size.X%2 != 0 || size.Y%2 != 0 {
			return nil, fmt.Errorf("hwcodec: baseline 4:2:0 requires even dimensions")
		}
		e, err := hw.NewEncoder(ctx, hw.H264, size.X, size.Y, hw.WithInputFormat(hw.BGRA), hw.WithProfile(hw.ProfileBaseline), hw.WithLowLatency(), hw.WithFrameRate(o.FPS), hw.WithBitrate(o.Bitrate), hw.WithKeyframeInterval(o.KeyframeInterval))
		if err != nil {
			return nil, err
		}
		return &encoder{e: e, step: max(1, int64(float64(hw.DefaultTimeScale)/o.FPS))}, nil
	}
}

type encoder struct {
	e         hw.Encoder
	pts, step int64
}

func (e *encoder) Encode(ctx context.Context, f frame.Frame, reset bool) ([]byte, error) {
	if err := f.Buffer.Validate(0); err != nil {
		return nil, err
	}
	b := f.Buffer
	pts := e.pts
	e.pts += e.step
	if err := e.e.Send(ctx, &hw.Frame{Width: b.Width, Height: b.Height, Format: hw.BGRA, Planes: [][]byte{b.Pix}, Strides: []int{b.Stride}, PTS: pts, ForceKeyframe: reset}); err != nil {
		return nil, fmt.Errorf("hardware encoder Send: %w", err)
	}
	for {
		p, err := e.e.Receive(ctx)
		if errors.Is(err, hw.ErrAgain) {
			if err = wait(ctx); err != nil {
				return nil, fmt.Errorf("hardware encoder waiting for output: %w", err)
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("hardware encoder Receive: %w", err)
		}
		if p.PTS != pts {
			return nil, fmt.Errorf("hwcodec: unexpected delayed frame PTS %d vs %d", p.PTS, pts)
		}
		if len(p.Data) == 0 {
			return nil, fmt.Errorf("hwcodec: empty packet")
		}
		if reset {
			if err = h264.ValidateStart(p.Data); err != nil {
				return nil, err
			}
		}
		return bytes.Clone(p.Data), nil
	}
}
func (e *encoder) Close() error { return e.e.Close() }
func wait(ctx context.Context) error {
	t := time.NewTimer(time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func defaultDecoderFactory(ctx context.Context, _ image.Point) (h264.Decoder, error) {
	d, e := hw.NewDecoder(ctx, hw.H264, hw.WithOutputFormat(hw.BGRA), hw.WithDecodeOrder())
	if e != nil {
		return nil, e
	}
	return &decoder{d: d}, nil
}

type decoder struct {
	d   hw.Decoder
	pts int64
}

func (d *decoder) Decode(ctx context.Context, data []byte) (*frame.Buffer, error) {
	reader := annexb.NewReader(bytes.NewReader(data), hw.H264)
	var out *frame.Buffer
	for {
		au, e := reader.Next()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return nil, e
		}
		d.pts++
		if e = d.d.Send(ctx, hw.Packet{Data: au, PTS: d.pts}); e != nil {
			return nil, fmt.Errorf("hardware decoder Send: %w", e)
		}
		for {
			f, e := d.d.Receive(ctx)
			if errors.Is(e, hw.ErrAgain) {
				if e = wait(ctx); e != nil {
					return nil, fmt.Errorf("hardware decoder waiting for output: %w", e)
				}
				continue
			}
			if e != nil {
				return nil, fmt.Errorf("hardware decoder Receive: %w", e)
			}
			out, e = copyFrame(f)
			f.Release()
			if e != nil {
				return nil, e
			}
			break
		}
	}
	if out == nil {
		return nil, fmt.Errorf("hwcodec: no decoded picture")
	}
	return out, nil
}
func copyFrame(f *hw.Frame) (*frame.Buffer, error) {
	if f == nil || f.Format != hw.BGRA || len(f.Planes) != 1 || len(f.Strides) != 1 || f.Width < 1 || f.Height < 1 || f.Strides[0] < f.Width*4 || f.Strides[0] > len(f.Planes[0])/f.Height {
		return nil, fmt.Errorf("hwcodec: invalid decoder output layout")
	}
	b, e := frame.New(f.Width, f.Height, 0)
	if e != nil {
		return nil, e
	}
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		copy(row, f.Planes[0][y*f.Strides[0]:y*f.Strides[0]+b.Width*4])
		for i := 3; i < len(row); i += 4 {
			row[i] = 255
		}
	}
	return b, nil
}
func (d *decoder) Close() error { return d.d.Close() }
