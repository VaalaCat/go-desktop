package session

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math/bits"
	"time"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// A codec offer is one feature bit per format. A server response contains at
// most one of these bits in the GDS1 Hello feature mask. The specialized H.264
// packet has no codec bit and its layout is unchanged.
const codecFeatures = FeatureCodecH264 | FeatureCodecH265 | FeatureCodecAV1 | FeatureCodecVP8 | FeatureCodecVP9

var defaultVideoCodecs = []media.Codec{media.H265, media.AV1, media.VP9, media.VP8, media.H264}

func codecID(c media.Codec) byte {
	switch c {
	case media.H264:
		return 1
	case media.H265:
		return 2
	case media.AV1:
		return 3
	case media.VP8:
		return 4
	case media.VP9:
		return 5
	}
	return 0
}
func codecFromID(i byte) media.Codec {
	switch i {
	case 1:
		return media.H264
	case 2:
		return media.H265
	case 3:
		return media.AV1
	case 4:
		return media.VP8
	case 5:
		return media.VP9
	}
	return ""
}
func codecFeature(c media.Codec) Features {
	i := codecID(c)
	if i == 0 {
		return 0
	}
	return FeatureCodecH264 << (i - 1)
}
func validateCodecList(codecs []media.Codec) error {
	if len(codecs) > 5 {
		return ErrProtocol
	}
	var seen Features
	for _, c := range codecs {
		k := codecFeature(c)
		if k == 0 || seen.Has(k) {
			return fmt.Errorf("session: invalid or duplicate codec %q", c)
		}
		seen |= k
	}
	return nil
}
func codecOffer(codecs []media.Codec) Features {
	var f Features
	for _, c := range codecs {
		f |= codecFeature(c)
	}
	return f
}
func negotiatedCodec(f Features) media.Codec {
	f &= codecFeatures
	if bits.OnesCount64(uint64(f)) != 1 {
		return ""
	}
	for i := byte(1); i <= 5; i++ {
		c := codecFromID(i)
		if f.Has(codecFeature(c)) {
			return c
		}
	}
	return ""
}
func (c *Client) VideoCodec() media.Codec {
	if v := negotiatedCodec(c.n.features); v != "" {
		return v
	}
	if !c.n.features.Has(FeatureVisualRaster) && c.n.features&(FeatureHybridVisual|FeatureNativeVideo) != 0 {
		return media.H264
	}
	return ""
}
func (s *Server) videoPreferences() []media.Codec {
	if len(s.Config.VideoCodecs) > 0 {
		return s.Config.VideoCodecs
	}
	return defaultVideoCodecs
}

type encoderOffer struct {
	codecs, regions       Features
	native, nativeRegions Features
}

func (s *Server) probeEncoders(ctx context.Context) (encoderOffer, error) {
	var out encoderOffer
	if s.Config.VideoProvider == nil {
		return out, nil
	}
	caps, e := s.Config.VideoProvider.Probe(ctx)
	if e != nil {
		return out, e
	}
	for _, c := range caps {
		if !c.Encode {
			continue
		}
		feature := codecFeature(c.Codec)
		if c.NativeEncode {
			out.native |= feature
			if c.NativeRegionEncode {
				out.nativeRegions |= feature
			}
		}
		if s.Config.VideoNative && c.NativeEncode || !s.Config.VideoNative && !c.NativeOnly {
			out.codecs |= feature
			if !s.Config.VideoNative || c.NativeRegionEncode {
				out.regions |= feature
			}
		}
	}
	out.codecs &= codecOffer(s.videoPreferences())
	return out, nil
}

func selectCodec(f Features, order []media.Codec) Features {
	for _, c := range order {
		k := codecFeature(c)
		if k != 0 && f.Has(k) {
			return k
		}
	}
	return 0
}

const genericVideoHeader = 36

// marshalGenericVideo stores exactly one configuration (optional) and one
// picture access unit. Reset is always a keyframe; sequence retains the same
// visual credit semantics as legacy H.264.
func marshalGenericVideo(p VideoPacket, limit int) ([]byte, error) {
	return marshalGenericVideoPrefix(p, limit, 0)
}
func marshalGenericVideoPrefix(p VideoPacket, limit, prefix int) ([]byte, error) {
	id := codecID(p.Codec)
	k := len(p.Config)
	l := len(p.Data)
	if id == 0 || p.Sequence == 0 || p.Size.X < 1 || p.Size.Y < 1 || p.Size.X > 65535 || p.Size.Y > 65535 || p.TimeScale == 0 || p.TimeScale > 1<<31-1 || p.PTS < 0 || l == 0 || k > MaxVideoBytes-l || k+l > limit-genericVideoHeader || p.Reset && !p.Keyframe || k > 0 && !p.Reset {
		return nil, ErrProtocol
	}
	out := make([]byte, prefix+genericVideoHeader+k+l)
	b := out[prefix:]
	binary.BigEndian.PutUint32(b, uint32(p.Size.X))
	binary.BigEndian.PutUint32(b[4:], uint32(p.Size.Y))
	binary.BigEndian.PutUint64(b[8:], p.Sequence)
	if p.Reset {
		b[16] = 1
	}
	b[17] = id
	if p.Keyframe {
		b[18] = 1
	}
	binary.BigEndian.PutUint64(b[20:], uint64(p.PTS))
	binary.BigEndian.PutUint32(b[28:], p.TimeScale)
	binary.BigEndian.PutUint32(b[32:], uint32(k))
	copy(b[36:], p.Config)
	copy(b[36+k:], p.Data)
	return out, nil
}
func parseNegotiatedVideoPacket(b []byte, maxPixels int, prior uint64, codec media.Codec) (VideoPacket, error) {
	if codec == "" {
		return parseVideoPacket(b, maxPixels, prior)
	}
	if len(b) <= genericVideoHeader || len(b)-genericVideoHeader > MaxVideoBytes || b[16] > 1 || b[17] != codecID(codec) || b[18] > 1 || b[19] != 0 {
		return VideoPacket{}, ErrProtocol
	}
	w, h := uint64(binary.BigEndian.Uint32(b)), uint64(binary.BigEndian.Uint32(b[4:]))
	seq := binary.BigEndian.Uint64(b[8:])
	reset, key := b[16] != 0, b[18] != 0
	ts := binary.BigEndian.Uint32(b[28:])
	pts := int64(binary.BigEndian.Uint64(b[20:]))
	k := uint64(binary.BigEndian.Uint32(b[32:]))
	if w == 0 || h == 0 || w > 65535 || h > 65535 || w*h > uint64(maxPixels) || seq == 0 || !reset && (prior == 0 || seq <= prior) || reset && !key || ts == 0 || ts > 1<<31-1 || pts < 0 || k >= uint64(len(b)-genericVideoHeader) || k > 0 && !reset {
		return VideoPacket{}, ErrProtocol
	}
	i := genericVideoHeader + int(k)
	return VideoPacket{Size: image.Pt(int(w), int(h)), Sequence: seq, Reset: reset, Codec: codec, PTS: pts, TimeScale: ts, Keyframe: key, Config: b[genericVideoHeader:i], Data: b[i:]}, nil
}

type genericEncoder struct {
	enc         video.Encoder
	native      bool
	origin      time.Time
	lastPTS     int64
	rate        *rateController // owned by the same picture worker; survives codec reset
	bitrate     int
	rateChanged time.Time
	noLiveRate  bool // remember a failed/unsupported setter for this session
}

func (g *genericEncoder) close() error {
	if g.enc != nil {
		if e := g.enc.Close(); e != nil {
			return e
		}
		g.enc = nil
	}
	g.origin = time.Time{}
	g.lastPTS = 0
	g.bitrate = 0
	g.rateChanged = time.Time{}
	return nil
}

const codecFrameTimeout = 250 * time.Millisecond

// A reset opens a hardware device/codec stream. Cold GPU initialization
// and async driver input credit can take longer than a steady frame.
// Retain the strict steady-state budget; never queue extra input to fake
// low-delay output. Caller context can always impose a shorter deadline.
const codecStartupTimeout = 3 * time.Second

func codecTimeout(reset bool) time.Duration {
	if reset {
		return codecStartupTimeout
	}
	return codecFrameTimeout
}

func retryCodecInput(ctx context.Context, send func() error) error {
	for {
		err := send()
		if !errors.Is(err, video.ErrAgain) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

const (
	liveRateInterval  = time.Second
	resetRateInterval = 3 * time.Second
)

// adaptRate runs between complete pictures on the encoder's calling lane.
// An unsupported driver may still accept a new budget by opening a new
// encoder; such resets are rate-limited because starting a hardware codec
// and delivering a keyframe is substantially more expensive than changing
// its rate in place. Any other SetBitrate error leaves encoder state unknown:
// abandon it and advertise the normal decoder reset before further output.
func (g *genericEncoder) adaptRate(ctx context.Context) (bool, error) {
	if g.rate == nil || g.enc == nil || g.bitrate <= 0 {
		return false, nil
	}
	want := g.rate.bitrate
	delta := want - g.bitrate
	if delta < 0 {
		delta = -delta
	}
	if want == g.bitrate || delta < g.bitrate/8 && want != g.rate.minRate && want != g.rate.maxRate {
		return false, nil
	}
	now := time.Now()
	if now.Sub(g.rateChanged) < liveRateInterval {
		return false, nil
	}
	if !g.noLiveRate {
		err := setEncoderRate(ctx, g.enc, want)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err == nil {
			g.bitrate, g.rateChanged = want, now
			return false, nil
		}
		g.noLiveRate = true
		if !errors.Is(err, video.ErrUnsupported) {
			return true, nil
		}
	}
	return now.Sub(g.rateChanged) >= resetRateInterval, nil
}

func (g *genericEncoder) encode(ctx context.Context, cfg ServerConfig, c media.Codec, size image.Point, seq uint64, when time.Time, pixels *frame.Buffer, surface *frame.Surface, roi image.Rectangle, reset bool, limit, prefix int) ([]byte, error) {
	if g.rate != nil {
		start := time.Now()
		defer func() { g.rate.codecTime += time.Since(start) }()
	}
	if g.enc == nil || g.native != cfg.VideoNative {
		if g.enc != nil && g.native != cfg.VideoNative {
			g.noLiveRate = false
		}
		reset = true
	}
	if !reset {
		var err error
		reset, err = g.adaptRate(ctx)
		if err != nil {
			return nil, err
		}
	}
	if reset {
		if e := g.close(); e != nil {
			return nil, e
		}
	}
	if g.enc == nil {
		var e error
		opts := video.EncoderConfig{Codec: c, Size: size, TimeScale: video.DefaultTimeScale, FPS: cfg.VideoFPS, Bitrate: cfg.VideoBitrate, KeyframeInterval: cfg.VideoKeyframeInterval, Native: cfg.VideoNative, MaxSampleBytes: min(MaxVideoBytes, limit-genericVideoHeader)}
		if g.rate != nil {
			opts.FPS, opts.Bitrate = g.rate.fps, g.rate.bitrate
		}
		if !roi.Empty() {
			if surface == nil {
				return nil, frame.ErrSurfaceUnavailable
			}
			desc, x := surface.Desc()
			if x != nil {
				return nil, x
			}
			opts.SourceSize, opts.Region = desc.Size, roi
		}
		g.enc, e = cfg.VideoProvider.OpenEncoder(ctx, opts)
		if e != nil || g.enc == nil {
			return nil, errors.Join(e, ErrUnsupported)
		}
		g.native = opts.Native
		g.origin = when
		g.bitrate = opts.Bitrate
		g.rateChanged = time.Now()
	}
	pts := int64(0)
	if !when.IsZero() && !g.origin.IsZero() {
		pts = when.Sub(g.origin).Microseconds() * int64(video.DefaultTimeScale) / 1_000_000
	}
	if !reset && pts <= g.lastPTS {
		pts = g.lastPTS + 1
	}
	if pts < 0 {
		pts = 0
	}
	cc, cancel := context.WithTimeout(ctx, codecTimeout(reset))
	defer cancel()
	if e := retryCodecInput(cc, func() error {
		return g.enc.Send(cc, video.Input{Buffer: pixels, Surface: surface, PTS: pts, TimeScale: video.DefaultTimeScale, ForceKeyframe: reset})
	}); e != nil {
		return nil, fmt.Errorf("session: encoder input: %w", e)
	}
	// A low-delay encoder may deliver a configuration packet separately or
	// complete asynchronously. Never queue a second input to force an output.
	var config []byte
	for {
		s, e := g.enc.Receive(cc)
		if errors.Is(e, video.ErrAgain) {
			t := time.NewTimer(time.Millisecond)
			select {
			case <-cc.Done():
				t.Stop()
				return nil, fmt.Errorf("session: encoder output after accepted frame: %w", cc.Err())
			case <-t.C:
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		if s.Codec != c || s.TimeScale != video.DefaultTimeScale || s.Validate(MaxVideoBytes) != nil {
			return nil, ErrProtocol
		}
		if s.Configuration {
			if !reset || len(config) > 0 {
				return nil, ErrProtocol
			}
			config = s.Data
			continue
		}
		if s.PTS != pts || s.Discontinuity && !reset || reset && !s.Keyframe {
			return nil, ErrProtocol
		}
		p := VideoPacket{Size: size, Sequence: seq, Reset: reset, Codec: c, Data: s.Data, Config: config, PTS: pts, TimeScale: s.TimeScale, Keyframe: s.Keyframe}
		body, e := marshalGenericVideoPrefix(p, limit, prefix)
		if e == nil {
			g.lastPTS = pts
		}
		return body, e
	}
}

// CodecDecoder is the optional protocol-neutral decoder adapter. Use one
// instance per ordered stream, and close each returned Picture when rendering
// has finished. Legacy H264 SurfaceDecoder remains available unchanged.
type CodecDecoder struct {
	Provider video.Provider
	Native   bool
	d        video.Decoder
	codec    media.Codec
	size     image.Point
	scale    uint32
	seq      uint64
	pts      int64
	invalid  bool
}

func (d *CodecDecoder) Close() error {
	var e error
	if d.d != nil {
		e = d.d.Close()
		if e != nil {
			d.invalid = true
			return e
		}
		d.d = nil
	}
	d.seq = 0
	d.invalid = false
	return e
}
func (d *CodecDecoder) Decode(ctx context.Context, p VideoPacket) (pic *video.Picture, err error) {
	if d.Provider == nil || p.Sequence == 0 || len(p.Payload()) == 0 || len(p.Config) > MaxVideoBytes-len(p.Payload()) || p.Size.X < 1 || p.Size.Y < 1 || int64(p.Size.X)*int64(p.Size.Y) > frame.DefaultMaxPixels {
		return nil, ErrProtocol
	}
	c := p.Codec
	if c == "" {
		c = media.H264
	}
	pts, scale, key := p.PTS, p.TimeScale, p.Keyframe
	if scale == 0 && c == media.H264 && len(p.AnnexB) > 0 {
		pts = int64(p.Sequence)
		scale = video.DefaultTimeScale
		key = p.Reset
	}
	if scale == 0 || pts < 0 || p.Reset && !key || len(p.Config) > 0 && !p.Reset || codecID(c) == 0 {
		return nil, ErrProtocol
	}
	if !p.Reset && (d.invalid || d.d == nil || d.codec != c || d.size != p.Size || d.scale != scale || p.Sequence <= d.seq || pts <= d.pts) {
		return nil, ErrProtocol
	}
	if p.Reset {
		if err = d.Close(); err != nil {
			return nil, err
		}
		d.d, err = d.Provider.OpenDecoder(ctx, video.DecoderConfig{Codec: c, Size: p.Size, TimeScale: scale, Native: d.Native})
		if err != nil || d.d == nil {
			return nil, errors.Join(err, ErrUnsupported)
		}
		d.codec, d.size, d.scale = c, p.Size, scale
	}
	defer func() {
		if err != nil {
			if pic != nil {
				_ = pic.Close()
				pic = nil
			}
			d.invalid = true
			_ = d.Close()
		}
	}()
	cc, cancel := context.WithTimeout(ctx, codecTimeout(p.Reset))
	defer cancel()
	if len(p.Config) > 0 {
		if err = retryCodecInput(cc, func() error {
			return d.d.Send(cc, media.Sample{Codec: c, TimeScale: scale, Data: p.Config, Configuration: true, Discontinuity: true})
		}); err != nil {
			return nil, fmt.Errorf("session: decoder configuration: %w", err)
		}
	}
	if err = retryCodecInput(cc, func() error {
		return d.d.Send(cc, media.Sample{Codec: c, TimeScale: scale, PTS: pts, Keyframe: key, Data: p.Payload(), Discontinuity: p.Reset && len(p.Config) == 0})
	}); err != nil {
		return nil, fmt.Errorf("session: decoder input: %w", err)
	}
	for {
		pic, err = d.d.Receive(cc)
		if errors.Is(err, video.ErrAgain) {
			t := time.NewTimer(time.Millisecond)
			select {
			case <-cc.Done():
				t.Stop()
				return nil, fmt.Errorf("session: decoder output after accepted access unit: %w", cc.Err())
			case <-t.C:
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if pic == nil || pic.PTS != pts || pic.TimeScale != scale {
			return pic, fmt.Errorf("session: decoder returned unexpected picture")
		}
		if d.Native {
			if pic.Surface == nil || pic.Buffer != nil {
				return pic, ErrProtocol
			}
			desc, e := pic.Surface.Desc()
			if e != nil || desc.Size != p.Size {
				return pic, ErrProtocol
			}
		} else if pic.Buffer == nil || pic.Surface != nil || pic.Buffer.Bounds().Size() != p.Size || pic.Buffer.Validate(frame.DefaultMaxPixels) != nil {
			return pic, ErrProtocol
		}
		d.seq, d.pts = p.Sequence, pts
		return pic, nil
	}
}

// nextGenericVideo bypasses CPU snapshots for a native provider and holds
// only the current acquisition during encode.
func (s *Server) nextGenericVideo(ctx context.Context, v *videoState, n negotiation, prior uint64, c media.Codec) ([]byte, error) {
	for {
		var seq uint64
		var when time.Time
		var sz image.Point
		var surface *frame.Surface
		var pixels *frame.Buffer
		var ch <-chan struct{}
		if s.Config.VideoNative {
			src, ok := s.Source.(frame.SurfaceSource)
			if !ok {
				return nil, ErrUnsupported
			}
			f, wait, e := src.SnapshotSurface(ctx)
			if e != nil {
				return nil, e
			}
			if f.Surface == nil {
				return nil, frame.ErrSurfaceUnavailable
			}
			desc, e := f.Surface.Desc()
			if e != nil {
				_ = f.Close()
				return nil, e
			}
			seq, when, sz, surface, ch = f.Sequence, f.Time, desc.Size, f.Surface, wait
		} else {
			f, wait, e := desktop.ReadPixels(ctx, s.Source)
			if e != nil {
				return nil, e
			}
			if f.Buffer == nil || f.Buffer.Validate(n.pixels) != nil {
				return nil, ErrProtocol
			}
			seq, when, sz, ch = f.Sequence, f.Time, f.Buffer.Bounds().Size(), wait
			// Materialize only when pixels are actually sent to the encoder.
			if prior == 0 || seq != prior {
				pixels = f.Materialize().Buffer
			}
		}
		if prior != 0 && seq == prior {
			if surface != nil {
				_ = surface.Close()
			}
			if e := waitVisual(ctx, ch, 0); e != nil {
				return nil, e
			}
			continue
		}
		if seq == 0 || sz.X < 1 || sz.Y < 1 || sz.X > 65535 || sz.Y > 65535 || int64(sz.X)*int64(sz.Y) > int64(n.pixels) {
			if surface != nil {
				_ = surface.Close()
			}
			return nil, ErrProtocol
		}
		reset := prior == 0 || seq < prior || v.last != prior || v.size != sz || v.generic.enc == nil
		body, e := v.generic.encode(ctx, s.Config, c, sz, seq, when, pixels, surface, image.Rectangle{}, reset, n.limit, 0)
		if surface != nil {
			_ = surface.Close()
		}
		if e != nil {
			v.close()
			return nil, e
		}
		v.last, v.size = seq, sz
		return body, nil
	}
}

// videoClock enforces stable size/timebase and monotonically increasing PTS
// between resets before a host receives a generic packet.
type videoClock struct {
	size  image.Point
	scale uint32
	pts   int64
}

func (c videoClock) valid(p VideoPacket) bool {
	return p.TimeScale == 0 || p.Reset || (c.scale == p.TimeScale && c.size == p.Size && p.PTS > c.pts)
}
func (c *videoClock) accept(p VideoPacket) {
	*c = videoClock{size: p.Size, scale: p.TimeScale, pts: p.PTS}
}

// CodecDecodedVisual owns one video.Picture lease for a full or ROI video
// update. Exact frames belong to the lossless desktop context and never
// incorporate decoded lossy pixels.
type CodecDecodedVisual struct {
	Mode    VisualMode
	Frame   frame.Frame
	Picture *video.Picture
	Region  image.Rectangle
	Reset   bool
}

func (v CodecDecodedVisual) Close() error { return v.Picture.Close() }

// CodecVisualDecoder optionally converts ordered negotiated visual updates
// into renderable CPU/GPU picture leases. Close after use; the renderer must
// not modify the exact Frame or retain borrowed pixels across updates.
type CodecVisualDecoder struct{ Decoder CodecDecoder }

func (d *CodecVisualDecoder) Close() error { return d.Decoder.Close() }
func (d *CodecVisualDecoder) Decode(ctx context.Context, v VisualUpdate) (CodecDecodedVisual, error) {
	switch v.Mode {
	case VisualLossless:
		if v.Frame.Buffer == nil {
			return CodecDecodedVisual{}, ErrFramePayload
		}
		if e := d.Close(); e != nil {
			return CodecDecodedVisual{}, e
		}
		return CodecDecodedVisual{Mode: v.Mode, Frame: v.Frame, Reset: v.Reset}, nil
	case VisualVideo, VisualRegion:
		if v.Mode == VisualRegion && (v.Frame.Buffer == nil || !v.Region.In(v.Frame.Buffer.Bounds()) || v.Region.Size() != v.Video.Size) {
			return CodecDecodedVisual{}, ErrProtocol
		}
		p, e := d.Decoder.Decode(ctx, v.Video)
		if e != nil {
			return CodecDecodedVisual{}, e
		}
		return CodecDecodedVisual{Mode: v.Mode, Frame: v.Frame, Picture: p, Region: v.Region, Reset: v.Reset}, nil
	default:
		return CodecDecodedVisual{}, ErrProtocol
	}
}
