// Package hwcodec supplies a transport-independent, hardware-only video
// provider using the existing no-CGO system codec binding. It does not
// launch FFmpeg, use a codec subprocess or import native libraries into core.
package hwcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"runtime"
	"sync/atomic"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	hw "github.com/shibukawa/hwmediacodec"
)

// RenderNode optionally selects the direct VA native surface device on Linux.
type Provider struct{ RenderNode string }

var _ video.Provider = Provider{}

func codecFor(c media.Codec) (hw.Codec, error) {
	switch c {
	case media.H264:
		return hw.H264, nil
	case media.H265:
		return hw.HEVC, nil
	case media.AV1:
		return hw.AV1, nil
	default:
		return "", fmt.Errorf("%w: %s unavailable in current native hardware backend", video.ErrUnsupported, c)
	}
}
func fromCodec(c hw.Codec) media.Codec {
	switch c {
	case hw.H264:
		return media.H264
	case hw.HEVC:
		return media.H265
	case hw.AV1:
		return media.AV1
	default:
		return ""
	}
}
func mapError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, hw.ErrAgain):
		return video.ErrAgain
	case errors.Is(err, hw.ErrClosed):
		return video.ErrClosed
	case errors.Is(err, hw.ErrUnsupported):
		return errors.Join(video.ErrUnsupported, err)
	default:
		return err
	}
}
func (p Provider) Probe(ctx context.Context) ([]video.Capability, error) {
	if runtime.GOOS == "android" {
		return probePlatformCPUDecoder(ctx)
	}
	caps, cpuErr := hw.Probe(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	type key struct {
		backend  string
		codec    media.Codec
		hardware bool
	}
	var out []video.Capability
	seen := map[key]int{}
	for _, c := range caps {
		v := fromCodec(c.Codec)
		if v == "" || !c.Hardware {
			continue
		}
		k := key{c.Backend, v, c.Hardware}
		i, ok := seen[k]
		if !ok {
			i = len(out)
			seen[k] = i
			out = append(out, video.Capability{Codec: v, Backend: c.Backend, Hardware: c.Hardware, MaxSize: image.Pt(c.MaxWidth, c.MaxHeight)})
		}
		switch c.Direction {
		case hw.Decode:
			out[i].Decode = true
		case hw.Encode:
			out[i].Encode = true
		}
		// A combined read/write capability cannot promise more than either direction.
		if c.MaxWidth > 0 && (out[i].MaxSize.X == 0 || c.MaxWidth < out[i].MaxSize.X) {
			out[i].MaxSize.X = c.MaxWidth
		}
		if c.MaxHeight > 0 && (out[i].MaxSize.Y == 0 || c.MaxHeight < out[i].MaxSize.Y) {
			out[i].MaxSize.Y = c.MaxHeight
		}
	}
	native, e := probeNative(ctx, p.RenderNode)
	if e == nil {
		for i := range native {
			native[i].NativeOnly = true
		}
		out = append(out, native...)
	} else if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if len(out) == 0 && cpuErr != nil {
		return nil, mapError(cpuErr)
	}
	return out, nil
}

type decoder struct {
	cfg                                       video.DecoderConfig
	open                                      func(context.Context) (hw.Decoder, error)
	dec                                       hw.Decoder
	leases                                    atomic.Int32
	config                                    []byte
	track                                     uint32
	started, flushed, drained, closed, failed bool
}

func (p Provider) OpenDecoder(ctx context.Context, cfg video.DecoderConfig) (video.Decoder, error) {
	cfg, err := cfg.Normalize()
	if err != nil {
		return nil, err
	}
	if cfg.Native {
		return openNativeDecoder(ctx, p.RenderNode, cfg)
	}
	if d, handled, e := openPlatformCPUDecoder(ctx, cfg); handled {
		return d, e
	}
	c, err := codecFor(cfg.Codec)
	if err != nil {
		return nil, err
	}
	return openDecoder(ctx, cfg, func(ctx context.Context) (hw.Decoder, error) {
		return hw.NewDecoder(ctx, c, hw.WithOutputFormat(hw.BGRA), hw.WithTimeScale(int32(cfg.TimeScale)), hw.WithDecodeOrder())
	})
}
func openDecoder(ctx context.Context, cfg video.DecoderConfig, open func(context.Context) (hw.Decoder, error)) (*decoder, error) {
	d, e := open(ctx)
	if e != nil {
		return nil, mapError(e)
	}
	if d == nil {
		return nil, video.ErrUnsupported
	}
	return &decoder{cfg: cfg, open: open, dec: d}, nil
}

// reopen never returns stale frames after a source discontinuity. Previously
// leased pictures stay owned by their caller per the hardware binding contract.
func (d *decoder) reopen(ctx context.Context) error {
	if d.dec != nil {
		if e := d.dec.Close(); e != nil {
			d.failed = true
			return e
		}
		d.dec = nil
	}
	next, e := d.open(ctx)
	if e != nil {
		d.failed = true
		return mapError(e)
	}
	if next == nil {
		d.failed = true
		return video.ErrUnsupported
	}
	d.dec = next
	d.started = false
	d.flushed = false
	d.drained = false
	d.config = nil
	return nil
}
func (d *decoder) Send(ctx context.Context, s media.Sample) error {
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Codec != d.cfg.Codec || s.TimeScale != d.cfg.TimeScale || (d.track != 0 && s.TrackID != 0 && s.TrackID != d.track) {
		return fmt.Errorf("video: sample codec, clock or track mismatch")
	}
	if err := s.Validate(d.cfg.MaxSampleBytes); err != nil {
		return err
	}
	if d.flushed && !d.drained && !s.Discontinuity {
		return video.ErrAgain
	}
	if s.Discontinuity && (d.started || d.flushed) || s.Configuration && d.started || d.flushed {
		if e := d.reopen(ctx); e != nil {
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
	data := s.Data
	if !d.started && len(d.config) > 0 && !bytes.HasPrefix(data, d.config) {
		if len(data) > d.cfg.MaxSampleBytes-len(d.config) {
			return fmt.Errorf("video: merged configuration exceeds byte limit")
		}
		data = make([]byte, 0, len(d.config)+len(s.Data))
		data = append(data, d.config...)
		data = append(data, s.Data...)
	}
	pkt := hw.Packet{Data: data, PTS: s.PTS, DTS: s.PTS, Keyframe: s.Keyframe}
	if s.HasDTS {
		pkt.DTS = s.DTS
	}
	if err := d.dec.Send(ctx, pkt); err != nil {
		if !errors.Is(err, hw.ErrAgain) {
			d.failed = true
		}
		return mapError(err)
	}
	// ErrAgain denotes an unconsumed sample, including its track identity.
	if s.TrackID != 0 {
		d.track = s.TrackID
	}
	d.started = true
	d.config = nil
	return nil
}
func (d *decoder) Receive(ctx context.Context) (*video.Picture, error) {
	if d.closed || d.failed {
		return nil, video.ErrClosed
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if d.leases.Load() >= int32(d.cfg.MaxPictures) {
		return nil, video.ErrAgain
	}
	f, e := d.dec.Receive(ctx)
	if e != nil {
		if errors.Is(e, io.EOF) {
			d.drained = true
		}
		return nil, mapError(e)
	}
	if f == nil {
		return nil, fmt.Errorf("video: decoder returned nil frame")
	}
	if f.Format != hw.BGRA || len(f.Planes) != 1 || len(f.Strides) != 1 || f.Width < 1 || f.Height < 1 || f.Width > 65535 || f.Height > 65535 || int64(f.Width)*int64(f.Height) > int64(d.cfg.MaxPixels) || d.cfg.Size != (image.Pt(0, 0)) && d.cfg.Size != image.Pt(f.Width, f.Height) {
		f.Release()
		d.failed = true
		return nil, fmt.Errorf("video: invalid or unexpected decoded BGRA dimensions")
	}
	// Retain the backend's CPU bytes directly. No unconditional full-picture
	// copy or second upload. The caller must Close the Picture after rendering.
	b := &frame.Buffer{Pix: f.Planes[0], Stride: f.Strides[0], Width: f.Width, Height: f.Height}
	if e = b.Validate(d.cfg.MaxPixels); e != nil {
		f.Release()
		d.failed = true
		return nil, e
	}
	d.leases.Add(1)
	out, e := video.NewPixels(b, f.PTS, d.cfg.TimeScale, func() { f.Release(); d.leases.Add(-1) })
	if e != nil {
		f.Release()
		d.leases.Add(-1)
		return nil, e
	}
	return out, nil
}
func (d *decoder) Flush(ctx context.Context) error {
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if e := d.dec.Flush(ctx); e != nil {
		return mapError(e)
	}
	d.flushed = true
	d.drained = false
	return nil
}
func (d *decoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	d.config = nil
	if d.dec != nil {
		return d.dec.Close()
	}
	return nil
}

type encoder struct {
	cfg                            video.EncoderConfig
	enc                            hw.Encoder
	first, closed, failed, flushed bool
	lastPTS                        int64
	accepted                       bool
	queued                         int
}

func (p Provider) OpenEncoder(ctx context.Context, cfg video.EncoderConfig) (video.Encoder, error) {
	cfg, e := cfg.Normalize()
	if e != nil {
		return nil, e
	}
	if cfg.Native {
		return openNativeEncoder(ctx, p.RenderNode, cfg)
	}
	c, e := codecFor(cfg.Codec)
	if e != nil {
		return nil, e
	}
	if cfg.Size.X%2 != 0 || cfg.Size.Y%2 != 0 {
		return nil, fmt.Errorf("video: NV12 hardware encoding requires even dimensions")
	}
	profile := hw.ProfileMain
	if cfg.Codec == media.H264 {
		profile = hw.ProfileBaseline
	}
	enc, e := hw.NewEncoder(ctx, c, cfg.Size.X, cfg.Size.Y, hw.WithInputFormat(hw.BGRA), hw.WithTimeScale(int32(cfg.TimeScale)), hw.WithFrameRate(cfg.FPS), hw.WithBitrate(cfg.Bitrate), hw.WithProfile(profile), hw.WithLowLatency(), hw.WithKeyframeInterval(cfg.KeyframeInterval))
	if e != nil {
		return nil, mapError(e)
	}
	if enc == nil {
		return nil, video.ErrUnsupported
	}
	return &encoder{cfg: cfg, enc: enc, first: true}, nil
}
func (e *encoder) Send(ctx context.Context, i video.Input) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	if e.accepted && i.PTS <= e.lastPTS {
		return fmt.Errorf("video: encoder PTS must strictly increase")
	}
	if e.queued >= 8 || e.flushed && e.queued != 0 {
		return video.ErrAgain
	}
	b := i.Buffer
	err := e.enc.Send(ctx, &hw.Frame{Width: b.Width, Height: b.Height, Format: hw.BGRA, Planes: [][]byte{b.Pix}, Strides: []int{b.Stride}, PTS: i.PTS, ForceKeyframe: i.ForceKeyframe || !e.accepted || e.flushed})
	if err != nil {
		if !errors.Is(err, hw.ErrAgain) {
			e.failed = true
		}
		return mapError(err)
	}
	if e.flushed {
		e.first = true
	}
	e.accepted = true
	e.flushed = false
	e.lastPTS = i.PTS
	e.queued++
	return nil
}
func (e *encoder) Receive(ctx context.Context) (media.Sample, error) {
	if e.closed || e.failed {
		return media.Sample{}, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return media.Sample{}, err
	}
	p, err := e.enc.Receive(ctx)
	if err != nil {
		return media.Sample{}, mapError(err)
	}
	if e.queued > 0 {
		e.queued--
	}
	if len(p.Data) == 0 || len(p.Data) > e.cfg.MaxSampleBytes || e.first && !p.Keyframe {
		e.failed = true
		return media.Sample{}, fmt.Errorf("video: invalid encoder access unit")
	}
	s := media.Sample{Codec: e.cfg.Codec, Data: p.Data, PTS: p.PTS, DTS: p.DTS, HasDTS: true, TimeScale: e.cfg.TimeScale, Keyframe: p.Keyframe, Discontinuity: e.first}
	e.first = false
	return s, nil
}
func (e *encoder) Flush(ctx context.Context) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := e.enc.Flush(ctx); err != nil {
		return mapError(err)
	}
	e.flushed = true
	return nil
}
func (e *encoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.enc.Close()
}
