//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"

	"github.com/VaalaCat/go-desktop/codec/h264"
	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfwire"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

func mfVideoError(e error) error {
	if errors.Is(e, frame.ErrSurfaceUnavailable) {
		return errors.Join(video.ErrUnsupported, e)
	}
	return e
}

// DXVA hardware decoding is also exposed by synchronous inbox MFTs that
// are not registered under MFT_ENUM_FLAG_HARDWARE (notably H264). Require
// a real hardware device/profile, D3D11-aware transform, negotiated native
// NV12 samples and validate the output device/texture for every picture.
// Prefer the proven synchronous low-delay path, then async candidates.
func openMFVideoCore(ctx context.Context, spec mfVideoSpec, size image.Point) (*mfSurfaceDecoder, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	w, e := startMF()
	if e != nil {
		return nil, e
	}
	d := &mfSurfaceDecoder{worker: w, spec: spec, size: size}
	e = w.run(func() error {
		dev, e := newMFDevice(nil)
		if e != nil {
			return e
		}
		d.device = dev
		if !dev.supportsProfile(spec.dxva, size) {
			return fmt.Errorf("%w: no matching NV12 DXVA profile for %s", frame.ErrSurfaceUnavailable, spec.codec)
		}
		candidates, e := enumerateMFCodec(spec.subtype, false, false)
		if e != nil {
			return e
		}
		defer func() {
			for _, a := range candidates {
				a.Release()
			}
		}()
		var failures []error
		// A synchronous MFT can use DXVA directly, even if its registry
		// category is software. An async transform is supported by the
		// generic Send/Receive API, but is not a prerequisite for DXVA.
		for _, async := range []bool{false, true} {
			for _, a := range candidates {
				m, e := attachMFMode(a, dev, false, async)
				if e == nil {
					e = d.configure(m)
				}
				if e == nil {
					d.transform = m
					return nil
				}
				m.close()
				failures = append(failures, e)
			}
		}
		return fmt.Errorf("%w: no compatible DXVA %s decoder MFT: %w", frame.ErrSurfaceUnavailable, spec.codec, errors.Join(failures...))
	})
	if e != nil {
		d.Close()
		return nil, e
	}
	return d, nil
}

// OpenMFNativeDecoder provides one native-only, known-size 8-bit 4:2:0
// Media Foundation decoder. No pixel buffer is ever mapped or uploaded.
func OpenMFNativeDecoder(ctx context.Context, cfg video.DecoderConfig) (video.Decoder, error) {
	cfg, e := cfg.Normalize()
	if e != nil {
		return nil, e
	}
	if !cfg.Native || cfg.Size.X <= 0 || cfg.Size.Y <= 0 || cfg.Size.X%2 != 0 || cfg.Size.Y%2 != 0 || cfg.TimeScale > uint32(mfTimeScale) {
		return nil, video.ErrUnsupported
	}
	spec, e := mfSpec(cfg.Codec)
	if e != nil {
		return nil, e
	}
	core, e := openMFVideoCore(ctx, spec, cfg.Size)
	if e != nil {
		return nil, mfVideoError(e)
	}
	return &mfVideoDecoder{cfg: cfg, spec: spec, core: core}, nil
}

type mfDecoderEvents struct {
	input, output int
	drain         bool
}

// Hardware MFTs are asynchronous by definition on many Windows drivers.
// Poll only available events; Send/Receive never wait for an unbounded event.
func (q *mfDecoderEvents) poll(m *mfTransform) error {
	if m.events == nil {
		return nil
	}
	for i := 0; i < 64; i++ {
		var event *sys.IMFMediaEvent
		hr := m.events.GetEvent(sys.MF_EVENT_FLAG_NO_WAIT, &event)
		if hr == sys.MF_E_NO_EVENTS_AVAILABLE {
			return nil
		}
		if hr.Failed() || event == nil {
			return fmt.Errorf("hwcodec: MFT event poll: %s", hr)
		}
		var typ uint32
		var status sys.HRESULT
		hr = event.GetType(&typ)
		if hr == sys.S_OK {
			hr = event.GetStatus(&status)
		}
		event.Release()
		if hr.Failed() || status.Failed() || typ == sys.MEError {
			return fmt.Errorf("hwcodec: MFT decode event failure %s / %s", hr, status)
		}
		switch typ {
		case sys.METransformNeedInput:
			q.input++
		case sys.METransformHaveOutput:
			q.output++
		case sys.METransformDrainComplete:
			q.drain = true
		}
		if q.input > 1024 || q.output > 1024 {
			return errors.New("hwcodec: excessive native MFT event backlog")
		}
	}
	return nil
}

type mfVideoDecoder struct {
	cfg                                       video.DecoderConfig
	spec                                      mfVideoSpec
	core                                      *mfSurfaceDecoder
	events                                    mfDecoderEvents
	config                                    []byte
	track                                     uint32
	clock                                     mfwire.RelativeClock
	pending                                   mfwire.PictureClock
	started, flushed, drained, closed, failed bool
}

func (d *mfVideoDecoder) reset(ctx context.Context) error {
	// Core.active accounts even for Surface.Retain references held after a
	// Picture closes. Avoid retaining unbounded decoder generations.
	d.core.mu.Lock()
	active := d.core.active
	d.core.mu.Unlock()
	if active != 0 {
		return video.ErrAgain
	}
	if e := d.core.Close(); e != nil {
		return e
	}
	next, e := openMFVideoCore(ctx, d.spec, d.cfg.Size)
	if e != nil {
		d.failed = true
		return mfVideoError(e)
	}
	d.core = next
	d.events = mfDecoderEvents{}
	d.clock = mfwire.RelativeClock{}
	d.pending = mfwire.PictureClock{}
	d.config = nil
	d.started = false
	d.flushed = false
	d.drained = false
	return nil
}

func (d *mfVideoDecoder) Send(ctx context.Context, s media.Sample) error {
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if s.Codec != d.cfg.Codec || s.TimeScale != d.cfg.TimeScale || d.track != 0 && s.TrackID != 0 && s.TrackID != d.track {
		return errors.New("hwcodec: native decoder track/clock mismatch")
	}
	if e := s.Validate(min(d.cfg.MaxSampleBytes, maxCompressedAU)); e != nil {
		return e
	}
	var configuration []byte
	if s.Configuration {
		header, _, e := mfCodecHeader(d.spec, s.Data)
		if e != nil || len(header) == 0 {
			return errors.New("hwcodec: invalid native decoder configuration")
		}
		configuration = header
	}
	if d.flushed && !d.drained && !s.Discontinuity {
		return video.ErrAgain
	}
	if d.flushed || d.started && (s.Discontinuity || s.Configuration) {
		if e := d.reset(ctx); e != nil {
			return e
		}
	}
	if s.Configuration {
		d.config = bytes.Clone(configuration)
		if s.TrackID != 0 {
			d.track = s.TrackID
		}
		return nil
	}
	if !d.started && !s.Keyframe {
		return video.ErrNeedKeyframe
	}
	data := s.Data
	if !d.started && len(d.config) > 0 && !bytes.HasPrefix(data, d.config) {
		if len(data) > min(d.cfg.MaxSampleBytes, maxCompressedAU)-len(d.config) {
			return errors.New("hwcodec: configuration merge above bound")
		}
		data = append(bytes.Clone(d.config), data...)
	}
	if !d.started {
		var e error
		if d.spec.codec == media.H264 {
			sps, pps, picture, idr, parseErr := surfaceAU(data)
			if parseErr != nil || len(sps) == 0 || len(pps) == 0 || len(picture) == 0 || !idr {
				return errors.Join(video.ErrNeedKeyframe, parseErr)
			}
		} else {
			data, e = mfNormalizePacket(d.spec, data, d.config, 4, true)
			if e != nil {
				return errors.Join(video.ErrNeedKeyframe, e)
			}
		}
	}
	data, lengths, e := mfCompressedInput(d.spec, data)
	if e != nil {
		return e
	}
	clock := d.clock
	if !d.started {
		clock = mfwire.RelativeClock{Scale: int64(s.TimeScale)}
		if d.spec.codec == media.H264 {
			clock.Origin = s.PTS
		}
	}
	pts, e := clock.ToMF(s.PTS)
	if e != nil {
		return e
	}
	var dts int64
	if s.HasDTS {
		dts, e = clock.ToMF(s.DTS)
		if e != nil {
			return e
		}
	}
	if d.spec.codec == media.H264 && d.pending.Full() {
		return video.ErrAgain
	}
	c := d.core
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active >= d.cfg.MaxPictures {
		return video.ErrAgain
	}
	e = c.worker.run(func() error {
		m := c.transform
		if e := d.events.poll(m); e != nil {
			return e
		}
		if m.events != nil && d.events.input == 0 {
			return video.ErrAgain
		}
		input, e := compressedSample(data, pts)
		if e != nil {
			return e
		}
		defer input.Release()
		if d.spec.nal {
			if hr := input.Attributes().SetBlob(&sys.MF_NALU_LENGTH_INFORMATION, lengths); hr.Failed() {
				return mfCheck("native decoder NAL lengths", hr)
			}
		}
		if s.Keyframe {
			input.Attributes().SetUINT32(&sys.MFSampleExtension_CleanPoint, 1)
		}
		if !d.started {
			input.Attributes().SetUINT32(&sys.MFSampleExtension_Discontinuity, 1)
		}
		if s.HasDTS {
			if hr := input.Attributes().SetUINT64(&sys.MFSampleExtension_DecodeTimestamp, uint64(dts)); hr.Failed() {
				return mfCheck("native decode timestamp", hr)
			}
		}
		hr := m.t.ProcessInput(m.in, input, 0)
		if hr == sys.MF_E_NOTACCEPTING {
			return video.ErrAgain
		}
		if hr.Failed() {
			return mfCheck("native decoder ProcessInput", hr)
		}
		if m.events != nil {
			d.events.input--
		}
		return nil
	})
	if e != nil {
		if !errors.Is(e, video.ErrAgain) {
			d.failed = true
		}
		return mfVideoError(e)
	}
	if s.TrackID != 0 {
		d.track = s.TrackID
	}
	d.config = nil
	d.clock = clock
	if d.spec.codec == media.H264 {
		if e = d.pending.Accept(pts, s.PTS); e != nil {
			d.failed = true
			return e
		}
	}
	d.started = true
	return nil
}

func (d *mfVideoDecoder) Receive(ctx context.Context) (*video.Picture, error) {
	if d.closed || d.failed {
		return nil, video.ErrClosed
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if d.drained {
		return nil, io.EOF
	}
	c := d.core
	c.mu.Lock()
	if c.active >= d.cfg.MaxPictures {
		c.mu.Unlock()
		return nil, video.ErrAgain
	}
	var f frame.SurfaceFrame
	var pts int64
	e := c.worker.run(func() error {
		m := c.transform
		if e := d.events.poll(m); e != nil {
			return e
		}
		if m.events != nil && d.events.output == 0 {
			if d.flushed && d.events.drain {
				return io.EOF
			}
			return video.ErrAgain
		}
		for i := 0; i < 8; i++ {
			got, hr, status := m.processOutput(nil)
			if hr == sys.MF_E_TRANSFORM_STREAM_CHANGE || hr == sys.S_OK && got == nil && status&sys.MFT_OUTPUT_DATA_BUFFER_NO_SAMPLE == sys.MFT_OUTPUT_DATA_BUFFER_FORMAT_CHANGE {
				got.Release()
				if e := c.selectOutput(m); e != nil {
					return e
				}
				continue
			}
			if m.events != nil {
				d.events.output--
			}
			if hr == sys.MF_E_TRANSFORM_NEED_MORE_INPUT || hr == sys.S_OK && got == nil {
				got.Release()
				if d.flushed && (m.events == nil || d.events.drain && d.events.output == 0) {
					return io.EOF
				}
				return video.ErrAgain
			}
			if hr.Failed() || got == nil {
				got.Release()
				return fmt.Errorf("hwcodec: native MFT ProcessOutput: %s", hr)
			}
			var actual int64
			if hr := got.GetSampleTime(&actual); hr != sys.S_OK {
				got.Release()
				return fmt.Errorf("hwcodec: native decoder output missing PTS: %s", hr)
			}
			var e error
			if d.spec.codec == media.H264 {
				pts, e = d.pending.Match(actual)
			} else {
				pts, e = mfRescale(actual, mfTimeScale, int64(d.cfg.TimeScale))
			}
			if e != nil {
				got.Release()
				return e
			}
			f, e = c.leaseOutput(got)
			return e
		}
		return errors.New("hwcodec: repeated native decoder format change")
	})
	c.mu.Unlock()
	if e != nil {
		if errors.Is(e, io.EOF) {
			if d.pending.Len() != 0 {
				d.failed = true
				return nil, fmt.Errorf("hwcodec: MF drain ended with %d accepted pictures missing", d.pending.Len())
			}
			d.drained = true
		} else if !errors.Is(e, video.ErrAgain) {
			d.failed = true
		}
		return nil, mfVideoError(e)
	}
	p, e := video.NewSurface(f.Surface, pts, d.cfg.TimeScale, func() {})
	if e != nil {
		f.Close()
		d.failed = true
		return nil, e
	}
	return p, nil
}
func (d *mfVideoDecoder) Flush(ctx context.Context) error {
	if d.closed || d.failed {
		return video.ErrClosed
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if d.flushed {
		return nil
	}
	d.flushed = true
	if !d.started {
		d.drained = true
		return nil
	}
	c := d.core
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.worker.run(func() error {
		for _, msg := range []uint32{sys.MFT_MESSAGE_NOTIFY_END_OF_STREAM, sys.MFT_MESSAGE_COMMAND_DRAIN} {
			if hr := c.transform.t.ProcessMessage(msg, 0); hr.Failed() {
				return mfCheck("native decoder drain", hr)
			}
		}
		return nil
	})
	if e != nil {
		d.failed = true
	}
	return e
}
func (d *mfVideoDecoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	d.config = nil
	return d.core.Close()
}

type mfVideoEncoder struct {
	cfg                               video.EncoderConfig
	core                              *mfSurfaceEncoder
	packet                            *media.Sample
	lastPTS, lastMF                   int64
	clock                             mfwire.RelativeClock
	accepted, flushed, closed, failed bool
}

func newMFVideoEncoder(ctx context.Context, cfg video.EncoderConfig, spec mfVideoSpec) (*mfSurfaceEncoder, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	w, e := startMF()
	if e != nil {
		return nil, e
	}
	c := &mfSurfaceEncoder{worker: w, size: cfg.Size, spec: spec, copyInput: true, sourceSize: cfg.SourceSize, region: cfg.Region,
		o:   Options{FPS: cfg.FPS, Bitrate: cfg.Bitrate, KeyframeInterval: cfg.KeyframeInterval},
		fps: uint32(math.Round(cfg.FPS * 1000)), duration: int64(math.Round(float64(mfTimeScale) / cfg.FPS))}
	return c, nil
}

// Verify a default-adapter hardware MFT can negotiate the requested native
// media types. The actual source-adapter negotiation repeats on first input.
func probeMFEncoder(ctx context.Context, cfg video.EncoderConfig, spec mfVideoSpec, region bool) error {
	c, e := newMFVideoEncoder(ctx, cfg, spec)
	if e != nil {
		return e
	}
	defer c.Close()
	return c.worker.run(func() error {
		dev, e := newMFDevice(nil)
		if e != nil {
			return e
		}
		c.device = dev
		cands, e := enumerateMFCodec(spec.subtype, true, true)
		if e != nil {
			return e
		}
		defer func() {
			for _, a := range cands {
				a.Release()
			}
		}()
		var failures []error
		for _, a := range cands {
			m, e := attachMFMode(a, dev, true, true)
			if e == nil {
				e = c.configure(m)
			}
			if e == nil {
				c.transform = m
				if region || c.copyInput {
					vpp, e := sys.NewVideoProcessorRegion(dev.video, dev.imm, uint32(c.inputSize().X), uint32(c.inputSize().Y), uint32(c.size.X), uint32(c.size.Y), c.fps, 1000)
					if e != nil {
						return e
					}
					supported := vpp.SupportsInputFormat(sys.DXGI_FORMAT_NV12) || vpp.SupportsInputFormat(sys.DXGI_FORMAT_B8G8R8A8_UNORM)
					vpp.Close()
					if !supported {
						return fmt.Errorf("%w: no native NV12/BGRA VPP input", frame.ErrSurfaceUnavailable)
					}
				}
				return nil
			}
			m.close()
			failures = append(failures, e)
		}
		return fmt.Errorf("%w: no hardware encoder MFT accepted native NV12: %w", frame.ErrSurfaceUnavailable, errors.Join(failures...))
	})
}
func OpenMFNativeEncoder(ctx context.Context, cfg video.EncoderConfig) (video.Encoder, error) {
	cfg, e := cfg.Normalize()
	if e != nil {
		return nil, e
	}
	if !cfg.Native || cfg.Size.X%2 != 0 || cfg.Size.Y%2 != 0 || cfg.TimeScale > uint32(mfTimeScale) {
		return nil, video.ErrUnsupported
	}
	if !cfg.Region.Empty() {
		if e = h264.ValidateRegionGeometry(cfg.SourceSize, cfg.Region); e != nil {
			return nil, mfVideoError(e)
		}
	}
	spec, e := mfSpec(cfg.Codec)
	if e != nil {
		return nil, e
	}
	if e = probeMFEncoder(ctx, cfg, spec, !cfg.Region.Empty()); e != nil {
		return nil, mfVideoError(e)
	}
	c, e := newMFVideoEncoder(ctx, cfg, spec)
	if e != nil {
		return nil, mfVideoError(e)
	}
	if cfg.Codec == media.AV1 {
		return &mfQueuedAV1Encoder{cfg: cfg, core: c, pending: newMFEncodeQueue(cfg.Size)}, nil
	}
	return &mfVideoEncoder{cfg: cfg, core: c}, nil
}
func (e *mfVideoEncoder) Send(ctx context.Context, i video.Input) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	if e.packet != nil {
		return video.ErrAgain
	}
	pts, err := mfRescale(i.PTS, int64(i.TimeScale), mfTimeScale)
	if err != nil {
		return err
	}
	if e.accepted && (i.PTS <= e.lastPTS || pts <= e.lastMF) {
		return errors.New("hwcodec: non-increasing native encoder PTS")
	}
	reset := !e.accepted || e.flushed || i.ForceKeyframe
	clock := e.clock
	if reset {
		clock = mfwire.RelativeClock{Scale: int64(i.TimeScale)}
		if e.cfg.Codec == media.H264 {
			clock.Origin = i.PTS
		}
	}
	mfPTS, err := clock.ToMF(i.PTS)
	if err != nil {
		return err
	}
	frameIn := frame.SurfaceFrame{Surface: i.Surface}
	b, err := e.core.encodeSurfaceAt(ctx, frameIn, reset, &mfPTS)
	if err != nil {
		e.failed = true
		return mfVideoError(err)
	}
	key, err := mfPacketHasKey(e.core.spec, b, e.core.header)
	if err != nil || reset && !key || len(b) > e.cfg.MaxSampleBytes || len(b) == 0 {
		e.failed = true
		return errors.New("hwcodec: invalid native encoder packet or missing requested keyframe")
	}
	p := media.Sample{Codec: e.cfg.Codec, Data: b, PTS: i.PTS, TimeScale: i.TimeScale, Keyframe: key, Discontinuity: reset}
	if e.core.hasDTS {
		p.DTS, err = clock.FromMF(e.core.lastDTS)
		if err != nil {
			e.failed = true
			return err
		}
		p.HasDTS = true
	}
	e.packet = &p
	e.clock = clock
	e.accepted = true
	e.lastPTS = i.PTS
	e.lastMF = pts
	e.flushed = false
	return nil
}
func (e *mfVideoEncoder) Receive(ctx context.Context) (media.Sample, error) {
	if e.closed || e.failed {
		return media.Sample{}, video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return media.Sample{}, err
	}
	if e.packet != nil {
		p := *e.packet
		e.packet = nil
		return p, nil
	}
	if e.flushed {
		return media.Sample{}, io.EOF
	}
	return media.Sample{}, video.ErrAgain
}
func (e *mfVideoEncoder) Flush(ctx context.Context) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Strict low-delay encoder has exactly one complete output per input.
	// Pending result remains available, no delayed MFT samples are assumed.
	e.flushed = true
	return nil
}
func (e *mfVideoEncoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	e.packet = nil
	return e.core.Close()
}

// ProbeMFNativeVideo checks DXVA format and D3D11 media-type negotiation
// (including inbox DXVA decoder MFTs) on the default hardware adapter.
// Encoding and decoding are attempted independently; no claim of a physical
// encode/decode round trip or all resolutions follows from this probe.
func ProbeMFNativeVideo(ctx context.Context) ([]video.Capability, error) {
	var out []video.Capability
	for _, codec := range []media.Codec{media.H264, media.H265, media.AV1} {
		if e := ctx.Err(); e != nil {
			return out, e
		}
		spec, _ := mfSpec(codec)
		cfg, _ := (video.EncoderConfig{Codec: codec, Size: image.Pt(640, 360), Native: true}).Normalize()
		cap := video.Capability{Codec: codec, Backend: "mediafoundation-d3d11", Hardware: true, NativeOnly: true}
		if c, e := openMFVideoCore(ctx, spec, cfg.Size); e == nil {
			cap.Decode = true
			cap.NativeDecode = true
			c.Close()
		}
		if e := probeMFEncoder(ctx, cfg, spec, false); e == nil {
			cap.Encode = true
			cap.NativeEncode = true
			roi := cfg
			roi.SourceSize = image.Pt(640, 360)
			roi.Region = image.Rect(0, 0, 320, 180)
			roi.Size = roi.Region.Size()
			if e = probeMFEncoder(ctx, roi, spec, true); e == nil {
				cap.NativeRegionEncode = true
			}
		}
		if cap.Decode || cap.Encode {
			out = append(out, cap)
		}
	}
	return out, ctx.Err()
}
