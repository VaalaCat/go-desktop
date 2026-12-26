//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	engine "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi"
	"github.com/VaalaCat/go-desktop/frame"
)

type directSurfaceDecoder struct {
	mu             sync.Mutex
	dev            *RenderDevice
	codec          *engine.NativeDecoder
	size           image.Point
	sequence       uint64
	active         int
	failed, closed bool
}

// DirectSurfaceDecoderFactoryOn uses the system libva DRM driver and an
// explicit render node. Empty node requires a uniquely identified GPU.
// VA surface pool leases stay pinned through DMA-BUF consumption.
func DirectSurfaceDecoderFactoryOn(node string) h264.SurfaceDecoderFactory {
	return func(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := (frame.SurfaceDesc{Kind: frame.SurfaceDMABuf, Format: frame.SurfaceNV12, Size: size}).Validate(); err != nil {
			return nil, err
		}
		d, err := OpenRenderDevice(node)
		if err != nil {
			return nil, err
		}
		codec, err := engine.NewNativeH264Decoder(d.display)
		if err != nil {
			_ = d.Close()
			return nil, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
		}
		return &directSurfaceDecoder{dev: d, codec: codec, size: size}, nil
	}
}
func DirectSurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	return DirectSurfaceDecoderFactoryOn("")(ctx, size)
}

func (d *directSurfaceDecoder) DecodeSurface(ctx context.Context, au []byte) (frame.SurfaceFrame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out frame.SurfaceFrame
	if d.closed || d.failed {
		return out, frame.ErrSurfaceUnavailable
	}
	if d.active >= maxNativeLeases {
		return out, ErrPoolBusy
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	seq := d.sequence + 1
	if err := d.codec.Send(ctx, au, int64(seq)); err != nil {
		return out, err
	}
	pic, err := d.codec.ReceiveNative(ctx)
	if err != nil {
		d.failed = true
		return out, err
	}
	if pic.Width != d.size.X || pic.Height != d.size.Y || pic.CropX != 0 || pic.CropY != 0 || pic.PTS != int64(seq) {
		pic.Release()
		d.failed = true
		return out, frame.ErrSurfaceUnavailable
	}
	surf, err := ExportNV12(ctx, Handle{Display: d.dev.display, ID: pic.ID}, d.size, d.dev.node, func() { pic.Release(); d.mu.Lock(); d.active--; d.mu.Unlock() })
	if err != nil {
		pic.Release()
		d.failed = true
		return out, err
	}
	d.sequence = seq
	d.active++
	return frame.SurfaceFrame{Surface: surf, Sequence: seq, Time: time.Now()}, nil
}
func (d *directSurfaceDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	if d.active != 0 {
		return fmt.Errorf("vaapi: native decoder leases still active")
	}
	if d.codec != nil {
		if err := d.codec.Close(); err != nil {
			return err
		}
		d.codec = nil
	}
	if d.dev != nil {
		if err := d.dev.Close(); err != nil {
			return err
		}
		d.dev = nil
	}
	d.closed = true
	return nil
}

// SurfaceDecoderFactory is the direct native default.
func SurfaceDecoderFactory(ctx context.Context, size image.Point) (h264.SurfaceDecoder, error) {
	return DirectSurfaceDecoderFactory(ctx, size)
}
