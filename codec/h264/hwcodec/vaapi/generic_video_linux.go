//go:build linux && (amd64 || arm64)

package vaapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/codec"
	engine "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/vaengine/vaapi"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

func codecError(e error) error {
	switch {
	case errors.Is(e, codec.ErrAgain):
		return video.ErrAgain
	case errors.Is(e, codec.ErrUnsupported), errors.Is(e, frame.ErrSurfaceUnavailable):
		return errors.Join(video.ErrUnsupported, e)
	case errors.Is(e, codec.ErrClosed), errors.Is(e, frame.ErrSurfaceReleased):
		return video.ErrClosed
	default:
		return e
	}
}

// OpenNativeVideoEncoder uses one synchronous VA encoder, direct surface input,
// and one bounded encoded output. No CPU pixel buffer or GStreamer involvement.
func OpenNativeVideoEncoder(ctx context.Context, node string, c video.EncoderConfig) (video.Encoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if !c.Native || c.MaxSampleBytes > 16<<20 || c.Size.X%2 != 0 || c.Size.Y%2 != 0 || !vaVideo(c.Codec) {
		return nil, video.ErrUnsupported
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	source, roi := c.Size, image.Rectangle{Max: c.Size}
	if c.SourceSize != (image.Point{}) {
		source, roi = c.SourceSize, c.Region
	}
	enc, e := newDirectEncoder(EncoderOptions{FPS: c.FPS, Bitrate: c.Bitrate, KeyframeInterval: c.KeyframeInterval, RenderNode: node}, source, roi)
	if e != nil {
		return nil, e
	}
	d := enc.(*directSurfaceEncoder)
	d.format = c.Codec
	d.timescale = int32(c.TimeScale)
	return &nativeVideoEncoder{cfg: c, enc: d, first: true}, nil
}
func vaVideo(c media.Codec) bool { return c == media.H264 || c == media.H265 || c == media.AV1 }

type nativeVideoEncoder struct {
	cfg                            video.EncoderConfig
	enc                            *directSurfaceEncoder
	pending                        *media.Sample
	first, flushed, closed, failed bool
	havePTS                        bool
	lastPTS                        int64
}

func (e *nativeVideoEncoder) Send(ctx context.Context, i video.Input) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if e.pending != nil {
		return video.ErrAgain
	}
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	if e.havePTS && i.PTS <= e.lastPTS {
		return fmt.Errorf("video: encoder PTS must strictly increase")
	}
	packet, err := e.enc.encodeAt(ctx, frame.SurfaceFrame{Surface: i.Surface, Time: time.Now()}, i.PTS, e.first || i.ForceKeyframe || e.flushed)
	if err != nil {
		e.failed = true
		return codecError(err)
	}
	if packet.PTS != i.PTS || len(packet.Data) > e.cfg.MaxSampleBytes || len(packet.Data) == 0 {
		e.failed = true
		return fmt.Errorf("video: invalid native encoded access unit")
	}
	out := media.Sample{Codec: e.cfg.Codec, Data: packet.Data, PTS: packet.PTS, DTS: packet.DTS, HasDTS: true, TimeScale: e.cfg.TimeScale, Keyframe: packet.Keyframe, Discontinuity: e.first || e.flushed}
	e.pending = &out
	e.first = false
	e.flushed = false
	e.havePTS = true
	e.lastPTS = i.PTS
	return nil
}
func (e *nativeVideoEncoder) Receive(ctx context.Context) (media.Sample, error) {
	if e.closed || e.failed {
		return media.Sample{}, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return media.Sample{}, err
	}
	if e.pending == nil {
		if e.flushed {
			return media.Sample{}, io.EOF
		}
		return media.Sample{}, video.ErrAgain
	}
	out := *e.pending
	e.pending = nil
	return out, nil
}
func (e *nativeVideoEncoder) Flush(ctx context.Context) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.flushed = true
	return nil
}
func (e *nativeVideoEncoder) Close() error {
	if e.closed {
		return nil
	}
	e.pending = nil
	if err := e.enc.Close(); err != nil {
		return err
	}
	e.closed = true
	return nil
}

// OpenNativeVideoDecoder exports decoded display-origin NV12 surfaces with
// explicit PRIME2 leases. Any incompatible native format/crop is rejected;
// no CPU fallback. Dynamic dimensions are supported when Size is unspecified.
func OpenNativeVideoDecoder(ctx context.Context, node string, c video.DecoderConfig) (video.Decoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	if !c.Native || c.MaxSampleBytes > 16<<20 || !vaVideo(c.Codec) {
		return nil, video.ErrUnsupported
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	dev, e := OpenRenderDevice(node)
	if e != nil {
		return nil, codecError(e)
	}
	d, e := engine.NewNativeVideoDecoder(dev.display, c.Codec, int32(c.TimeScale))
	if e != nil {
		_ = dev.Close()
		return nil, codecError(e)
	}
	return &nativeVideoDecoder{cfg: c, dev: dev, dec: d}, nil
}

type nativeVideoDecoder struct {
	mu                                        sync.Mutex
	cfg                                       video.DecoderConfig
	dev                                       *RenderDevice
	dec                                       *engine.NativeDecoder
	config                                    []byte
	active                                    atomic.Int32
	track                                     uint32
	started, flushed, drained, failed, closed bool
}

func (d *nativeVideoDecoder) reset() error {
	if d.active.Load() > 0 {
		return video.ErrAgain
	}
	if err := d.dec.Close(); err != nil {
		return codecError(err)
	}
	n, e := engine.NewNativeVideoDecoder(d.dev.display, d.cfg.Codec, int32(d.cfg.TimeScale))
	if e != nil {
		d.failed = true
		return codecError(e)
	}
	d.dec = n
	d.started = false
	d.flushed = false
	d.drained = false
	d.config = nil
	return nil
}
func (d *nativeVideoDecoder) Send(ctx context.Context, s media.Sample) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Codec != d.cfg.Codec || s.TimeScale != d.cfg.TimeScale || d.track != 0 && s.TrackID != 0 && d.track != s.TrackID {
		return fmt.Errorf("video: track or clock changed")
	}
	if e := s.Validate(d.cfg.MaxSampleBytes); e != nil {
		return e
	}
	if d.flushed && !d.drained && !s.Discontinuity {
		return video.ErrAgain
	}
	if s.Discontinuity && (d.started || d.flushed) || s.Configuration && d.started || d.flushed {
		if e := d.reset(); e != nil {
			return e
		}
	}
	if s.Configuration {
		if s.TrackID != 0 {
			d.track = s.TrackID
		}
		d.config = bytes.Clone(s.Data)
		return nil
	}
	if !d.started && !s.Keyframe {
		return video.ErrNeedKeyframe
	}
	if d.active.Load() >= int32(min(d.cfg.MaxPictures, 4)) {
		return video.ErrAgain
	}
	data := s.Data
	if !d.started && len(d.config) > 0 && !bytes.HasPrefix(data, d.config) {
		if len(data) > d.cfg.MaxSampleBytes-len(d.config) {
			return fmt.Errorf("video: configuration merge exceeds bound")
		}
		data = append(bytes.Clone(d.config), data...)
	}
	if e := d.dec.Send(ctx, data, s.PTS); e != nil {
		if !errors.Is(e, codec.ErrAgain) {
			d.failed = true
		}
		return codecError(e)
	}
	if s.TrackID != 0 {
		d.track = s.TrackID
	}
	d.started = true
	d.config = nil
	return nil
}
func (d *nativeVideoDecoder) Receive(ctx context.Context) (*video.Picture, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed {
		return nil, video.ErrClosed
	}
	if d.active.Load() >= int32(min(d.cfg.MaxPictures, 4)) {
		return nil, video.ErrAgain
	}
	p, e := d.dec.ReceiveNative(ctx)
	if e != nil {
		if errors.Is(e, io.EOF) {
			d.drained = true
		}
		return nil, codecError(e)
	}
	size := image.Pt(p.Width, p.Height)
	if p.Width < 1 || p.Height < 1 || int64(p.Width)*int64(p.Height) > int64(d.cfg.MaxPixels) || d.cfg.Size != (image.Point{}) && size != d.cfg.Size || p.CropX != 0 || p.CropY != 0 {
		p.Release()
		d.failed = true
		return nil, fmt.Errorf("%w: unsupported native visible geometry", video.ErrUnsupported)
	}
	surf, e := ExportNV12(ctx, Handle{Display: d.dev.display, ID: p.ID}, size, d.dev.node, func() { p.Release(); d.active.Add(-1) })
	if e != nil {
		p.Release()
		d.failed = true
		return nil, codecError(e)
	}
	d.active.Add(1)
	out, e := video.NewSurface(surf, p.PTS, d.cfg.TimeScale, func() {})
	if e != nil {
		// Constructor rejection releases the native surface.
		_ = surf.Close()
		return nil, e
	}
	return out, nil
}
func (d *nativeVideoDecoder) Flush(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if e := d.dec.Flush(ctx); e != nil {
		return codecError(e)
	}
	d.flushed = true
	d.drained = false
	return nil
}
func (d *nativeVideoDecoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	if d.active.Load() > 0 {
		return fmt.Errorf("video: close retained native pictures first")
	}
	if d.dec != nil {
		if e := d.dec.Close(); e != nil {
			return e
		}
		d.dec = nil
	}
	if d.dev != nil {
		if e := d.dev.Close(); e != nil {
			return e
		}
		d.dev = nil
	}
	d.closed = true
	return nil
}

// ProbeNativeVideo inspects actual profiles on the chosen DRM node, without
// loading GStreamer or modifying the OS display. Exact DMA-BUF modifier
// import/export and VPP availability are checked again on real frames.
func ProbeNativeVideo(ctx context.Context, node string) ([]video.Capability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dev, e := OpenRenderDevice(node)
	if e != nil {
		return nil, codecError(e)
	}
	caps, e := engine.ProbeNativeVideo(dev.display)
	region := false
	if e == nil {
		for _, c := range caps {
			if c.Encode {
				if vpp, pe := dev.NewProcessor(image.Pt(16, 16), 1); pe == nil {
					region = vpp.Close() == nil
				}
				break
			}
		}
	}
	closeErr := dev.Close()
	if e != nil {
		return nil, errors.Join(codecError(e), closeErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	var out []video.Capability
	for _, c := range caps {
		out = append(out, video.Capability{Codec: c.Codec, Backend: "vaapi-native", Hardware: true, NativeOnly: true, NativeDecode: c.Decode, NativeEncode: c.Encode, NativeRegionEncode: c.Encode && region, Decode: c.Decode, Encode: c.Encode, MaxSize: c.MaxSize})
	}
	return out, nil
}
