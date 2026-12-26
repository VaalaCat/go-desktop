//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"

	"github.com/VaalaCat/go-desktop/codec/h264"
	engine "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

type directSurfaceEncoder struct {
	format                media.Codec
	timescale             int32
	mu                    sync.Mutex
	o                     EncoderOptions
	source, size, aligned image.Point
	roi                   image.Rectangle
	dev                   *RenderDevice
	proc                  *Processor
	codec                 *engine.NativeEncoder
	stuck                 []*Imported
	pts, step             int64
	failed, closed        bool
}

func directOptions(o EncoderOptions) (EncoderOptions, error) {
	if o.FPS == 0 {
		o.FPS = 30
	}
	if o.Bitrate == 0 {
		o.Bitrate = 4000000
	}
	if o.KeyframeInterval == 0 {
		o.KeyframeInterval = 60
	}
	if math.IsNaN(o.FPS) || o.FPS < 1 || o.FPS > 120 || o.Bitrate < 1000 || o.Bitrate > 100000000 || o.KeyframeInterval < 1 || o.KeyframeInterval > 10000 {
		return o, fmt.Errorf("vaapi: invalid direct encoder options")
	}
	return o, nil
}
func newDirectEncoder(o EncoderOptions, src image.Point, roi image.Rectangle) (h264.SurfaceEncoder, error) {
	o, e := directOptions(o)
	if e != nil {
		return nil, e
	}
	if e = h264.ValidateRegionGeometry(src, roi); e != nil {
		return nil, e
	}
	size := roi.Size()
	aligned := image.Pt((size.X+15)&^15, (size.Y+15)&^15)
	if aligned.X > 65535 || aligned.Y > 65535 || int64(aligned.X)*int64(aligned.Y) > frame.DefaultMaxPixels {
		return nil, frame.ErrSurfaceUnavailable
	}
	return &directSurfaceEncoder{format: media.H264, timescale: 90000, o: o, source: src, size: size, roi: roi, aligned: aligned, step: max(1, int64(90000/o.FPS))}, nil
}

// DirectSurfaceEncoderFactory requires only the system VA driver and libva.
// It uses the same display for PRIME2 import, VPP when necessary, and H264.
// No GStreamer graph, CPU upload, pixel mapping, or hidden cross-device path.
func DirectSurfaceEncoderFactory(o EncoderOptions) h264.SurfaceEncoderFactory {
	return func(ctx context.Context, size image.Point) (h264.SurfaceEncoder, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return newDirectEncoder(o, size, image.Rectangle{Max: size})
	}
}
func DirectSurfaceRegionEncoderFactory(o EncoderOptions) h264.SurfaceRegionEncoderFactory {
	return func(ctx context.Context, source image.Point, roi image.Rectangle) (h264.SurfaceEncoder, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return newDirectEncoder(o, source, roi)
	}
}
func (e *directSurfaceEncoder) open(desc frame.SurfaceDesc) error {
	node, err := chooseRenderNode(e.o.RenderNode, desc.Device)
	if err != nil {
		return err
	}
	dev, err := OpenRenderDevice(node)
	if err != nil {
		return err
	}
	e.dev = dev
	e.codec, err = engine.NewNativeVideoEncoder(dev.display, e.format, e.size.X, e.size.Y, e.o.FPS, e.o.Bitrate, e.o.KeyframeInterval, e.timescale)
	if err == nil {
		e.aligned = e.codec.InputSize()
		if e.aligned.X > 65535 || e.aligned.Y > 65535 || int64(e.aligned.X)*int64(e.aligned.Y) > frame.DefaultMaxPixels {
			err = frame.ErrSurfaceUnavailable
			_ = e.codec.Close()
			e.codec = nil
		}
	}
	if err != nil {
		return errors.Join(err, dev.Close())
	}
	return nil
}
func (e *directSurfaceEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	pts := e.pts
	e.pts += e.step
	p, err := e.encodePacketLocked(ctx, f, pts, reset)
	return p.Data, err
}
func (e *directSurfaceEncoder) encodeAt(ctx context.Context, f frame.SurfaceFrame, pts int64, reset bool) (engine.NativePacket, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.encodePacketLocked(ctx, f, pts, reset)
}
func (e *directSurfaceEncoder) encodePacketLocked(ctx context.Context, f frame.SurfaceFrame, pts int64, reset bool) (engine.NativePacket, error) {
	if e.closed || e.failed {
		return engine.NativePacket{}, frame.ErrSurfaceUnavailable
	}
	desc, err := f.Surface.Desc()
	if err != nil {
		return engine.NativePacket{}, err
	}
	if desc.Kind != frame.SurfaceDMABuf || desc.Size != e.source {
		return engine.NativePacket{}, frame.ErrSurfaceUnavailable
	}
	if err = ctx.Err(); err != nil {
		return engine.NativePacket{}, err
	}
	if e.dev == nil {
		if err = e.open(desc); err != nil {
			e.failed = true
			return engine.NativePacket{}, fmt.Errorf("%w: %v", frame.ErrSurfaceUnavailable, err)
		}
	}
	if desc.Device != "" && desc.Device != e.dev.node {
		return engine.NativePacket{}, frame.ErrSurfaceUnavailable
	}
	var packet engine.NativePacket
	consume := func(h Handle) error { var x error; packet, x = e.codec.EncodePacket(ctx, h.ID, pts, reset); return x }
	if desc.Format == frame.SurfaceNV12 && e.roi == (image.Rectangle{Max: desc.Size}) && e.aligned == desc.Size {
		in, x := e.dev.Import(ctx, f.Surface)
		if x != nil {
			return engine.NativePacket{}, x
		}
		err = in.Use(consume)
		if err != nil {
			if x = in.Sync(); x != nil {
				e.stuck = append(e.stuck, in)
				e.failed = true
				return engine.NativePacket{}, errors.Join(err, x)
			}
		}
		if x = in.Close(); x != nil {
			e.stuck = append(e.stuck, in)
			err = errors.Join(err, x)
		}
	} else {
		if e.proc == nil {
			e.proc, err = e.dev.NewProcessor(e.aligned, 1)
			if err != nil {
				e.failed = true
				return engine.NativePacket{}, err
			}
		}
		err = e.proc.Process(ctx, f.Surface, e.roi, e.size, consume)
	}
	if err != nil {
		e.failed = true
		return engine.NativePacket{}, err
	}
	if reset && !packet.Keyframe {
		e.failed = true
		return engine.NativePacket{}, fmt.Errorf("vaapi: forced keyframe not produced")
	}
	if reset && e.format == media.H264 {
		if err = h264.ValidateStart(packet.Data); err != nil {
			e.failed = true
			return engine.NativePacket{}, err
		}
	}
	return packet, nil
}
func (e *directSurfaceEncoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	for _, in := range e.stuck {
		if err := in.Sync(); err != nil {
			return err
		}
		if err := in.Close(); err != nil {
			return err
		}
	}
	e.stuck = nil
	if e.codec != nil {
		if err := e.codec.Close(); err != nil {
			return err
		}
		e.codec = nil
	}
	if e.proc != nil {
		if err := e.proc.Close(); err != nil {
			return err
		}
		e.proc = nil
	}
	if e.dev != nil {
		if err := e.dev.Close(); err != nil {
			return err
		}
		e.dev = nil
	}
	e.closed = true
	return nil
}

// SurfaceEncoderFactory is the direct native default. The historical
// GStreamer implementation remains explicitly available.
func SurfaceEncoderFactory(o EncoderOptions) h264.SurfaceEncoderFactory {
	return DirectSurfaceEncoderFactory(o)
}
func SurfaceRegionEncoderFactory(o EncoderOptions) h264.SurfaceRegionEncoderFactory {
	return DirectSurfaceRegionEncoderFactory(o)
}
