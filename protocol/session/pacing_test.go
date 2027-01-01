package session

import (
	"bytes"
	"context"
	"errors"
	"image"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

// rateFixture deliberately is NOT a real AV1 codec. It uses an ordered fake
// access unit whose size tracks the configured rate; tests evaluate feedback
// and reset behavior, not physical codec quality or compression performance.
type rateFixture struct {
	live           bool
	unsupported    bool
	broken         bool
	opens, updates atomic.Int32
	actual         atomic.Int64
}

func (p *rateFixture) Probe(context.Context) ([]video.Capability, error) {
	return []video.Capability{{Codec: media.AV1, Encode: true}}, nil
}
func (p *rateFixture) OpenDecoder(context.Context, video.DecoderConfig) (video.Decoder, error) {
	return nil, video.ErrUnsupported
}
func (p *rateFixture) OpenEncoder(_ context.Context, cfg video.EncoderConfig) (video.Encoder, error) {
	c, err := cfg.Normalize()
	if err != nil {
		return nil, err
	}
	p.opens.Add(1)
	p.actual.Store(int64(c.Bitrate))
	e := &rateFixtureEncoder{cfg: c}
	if p.live {
		return &liveRateFixtureEncoder{rateFixtureEncoder: e, p: p}, nil
	}
	return e, nil
}

type rateFixtureEncoder struct {
	cfg    video.EncoderConfig
	sample *media.Sample
}

func (e *rateFixtureEncoder) Send(_ context.Context, i video.Input) error {
	if err := i.Validate(e.cfg); err != nil {
		return err
	}
	if e.sample != nil {
		return video.ErrAgain
	}
	data := make([]byte, max(512, int(float64(e.cfg.Bitrate)/8/e.cfg.FPS)))
	data[0] = i.Buffer.Pix[0]
	e.sample = &media.Sample{Codec: e.cfg.Codec, TimeScale: i.TimeScale, PTS: i.PTS, Keyframe: i.ForceKeyframe, Discontinuity: i.ForceKeyframe, Data: data}
	return nil
}
func (e *rateFixtureEncoder) Receive(context.Context) (media.Sample, error) {
	if e.sample == nil {
		return media.Sample{}, video.ErrAgain
	}
	s := *e.sample
	e.sample = nil
	return s, nil
}
func (e *rateFixtureEncoder) Close() error                { return nil }
func (e *rateFixtureEncoder) Flush(context.Context) error { return nil }

type liveRateFixtureEncoder struct {
	*rateFixtureEncoder
	p *rateFixture
}

func (e *liveRateFixtureEncoder) SetBitrate(ctx context.Context, rate int) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e.sample != nil {
		return errors.New("rate changed with pending output")
	}
	if e.p.unsupported {
		return video.ErrUnsupported
	}
	if e.p.broken {
		return errors.New("driver rate update failed")
	}
	e.cfg.Bitrate = rate
	e.p.actual.Store(int64(rate))
	e.p.updates.Add(1)
	return nil
}

// The delay is applied before each write to a synchronous stream. This
// models transport backpressure, not physical network RTT or real throughput.
type rateLink struct {
	net.Conn
	bitsPerSecond atomic.Int64
}

func (l *rateLink) Write(b []byte) (int, error) {
	if n := l.bitsPerSecond.Load(); n > 0 {
		time.Sleep(time.Duration(int64(len(b)) * 8 * int64(time.Second) / n))
	}
	return l.Conn.Write(b)
}

func TestPacingCongestionAndRecovery(t *testing.T) {
	for _, adaptive := range []bool{false, true} {
		name := "fixed"
		if adaptive {
			name = "adaptive"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				mem, _ := memory.New(solid(t, 64, 48, 1))
				defer mem.Close()
				producerDone := make(chan struct{})
				go func() {
					defer close(producerDone)
					tick := time.NewTicker(10 * time.Millisecond)
					defer tick.Stop()
					for i := byte(2); ; i++ {
						select {
						case <-ctx.Done():
							return
						case <-tick.C:
							if e := mem.PublishOwned(solid(t, 64, 48, i)); e != nil {
								return
							}
						}
					}
				}()
				defer func() { cancel(); <-producerDone }()
				a, b := net.Pipe()
				link := &rateLink{Conn: a}
				link.bitsPerSecond.Store(1_000_000)
				p := &rateFixture{live: true}
				cfg := ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoProvider: p, VideoFPS: 30, VideoBitrate: 4_000_000}
				samples := make(chan PacingSample, 4)
				if adaptive {
					cfg.Pacing = &PacingPolicy{OnSample: func(s PacingSample) { samples <- s }}
				}
				done := make(chan error, 1)
				go func() { done <- NewServer(mem, cfg).ServeConn(ctx, link) }()
				defer func() { b.Close(); <-done }()
				c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureNativeVideo, VideoCodecs: []media.Codec{media.AV1}})
				if e != nil {
					t.Fatal(e)
				}
				defer c.Close()
				var last uint64
				var s PacingSample
				var slowBytes, tailBytes int
				start := time.Now()
				for i := 0; i < 30; i++ {
					v, e := c.NextVideo(ctx)
					if e != nil || v.Sequence <= last || v.Reset != (i == 0) {
						t.Fatalf("frame %d seq=%d reset=%v err=%v", i, v.Sequence, v.Reset, e)
					}
					last = v.Sequence
					slowBytes += len(v.Data)
					if i >= 20 {
						tailBytes += len(v.Data)
					}
					if adaptive {
						s = <-samples
						if s.OutstandingRequests > pictureWindow {
							t.Fatal("unbounded credit", s)
						}
					}
				}
				elapsed := time.Since(start)
				if adaptive && (s.TargetBitrate >= 2_000_000 || s.TargetFPS >= 30 || s.JPEGQuality >= 80 || tailBytes >= 80_000 || p.updates.Load() == 0) {
					t.Fatalf("not adapted: %+v tail bytes %d update count %d", s, tailBytes, p.updates.Load())
				}
				if !adaptive && (slowBytes != 30*16666 || p.updates.Load() != 0) {
					t.Fatalf("fixed mode modified: bytes=%d updates=%d", slowBytes, p.updates.Load())
				}
				t.Logf("30 replies at 1Mbps: bytes=%d last10=%d elapsed=%v target=%d fps=%.2f provider=%d", slowBytes, tailBytes, elapsed, s.TargetBitrate, s.TargetFPS, p.actual.Load())
				if !adaptive {
					return
				}
				low := s.TargetBitrate
				link.bitsPerSecond.Store(100_000_000)
				for i := 0; i < 660; i++ {
					v, e := c.NextVideo(ctx)
					if e != nil || v.Sequence <= last || v.Reset {
						t.Fatalf("recovery frame %d seq=%d reset=%v err=%v", i, v.Sequence, v.Reset, e)
					}
					last = v.Sequence
					s = <-samples
				}
				t.Logf("recovered: bitrate %d -> %d fps=%.2f JPEG quality=%d actual provider=%d live updates=%d opens=%d", low, s.TargetBitrate, s.TargetFPS, s.JPEGQuality, p.actual.Load(), p.updates.Load(), p.opens.Load())
				if s.TargetBitrate != 4_000_000 || s.TargetFPS != 30 || s.JPEGQuality != 80 || p.actual.Load() < 3_500_000 || p.opens.Load() != 1 {
					t.Fatalf("not recovered: %+v actual=%d opens=%d", s, p.actual.Load(), p.opens.Load())
				}
			})
		})
	}
}

func TestPacingLeavesControlIndependentAndExactLatest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mem, _ := memory.New(solid(t, 64, 48, 1))
		defer mem.Close()
		f := &fixture{Desktop: mem, clipChanged: make(chan struct{}), physicalDone: make(chan struct{}), clip: desktop.ClipboardSnapshot{Sequence: 1}}
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- NewServer(f, ServerConfig{TrustedStream: true, AllowInput: true, AllowClipboard: true, VideoFPS: 2, Pacing: &PacingPolicy{MinFPS: 2}}).ServeConn(ctx, a)
		}()
		defer func() { b.Close(); <-done }()
		c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput | FeatureClipboard})
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		first, e := c.NextFrame(ctx)
		if e != nil || first.Sequence != 1 {
			t.Fatal(first, e)
		}
		synctest.Wait()
		start := time.Now()
		ev := desktop.Event{Kind: desktop.Key, Keysym: 65, Down: true}
		if e = c.Input(ctx, ev); e != nil {
			t.Fatal(e)
		}
		if got := <-mem.Events(); got != ev {
			t.Fatal(got)
		}
		if e = c.SetClipboard(ctx, desktop.ClipboardContent{Text: "测试文本"}); e != nil {
			t.Fatal(e)
		}
		clip, e := c.Clipboard(ctx)
		if e != nil || clip.Content.Text != "测试文本" {
			t.Fatal(clip, e)
		}
		if time.Since(start) != 0 {
			t.Fatal("control waited for frame pacing", time.Since(start))
		}
		for i := byte(2); i <= 4; i++ {
			if e = mem.PublishOwned(solid(t, 64, 48, i)); e != nil {
				t.Fatal(e)
			}
		}
		next, e := c.NextFrame(ctx)
		if e != nil || next.Sequence != 4 || !bytes.Equal(next.Buffer.Pix, solid(t, 64, 48, 4).Pix) {
			t.Fatalf("latest exact seq=%d err=%v", next.Sequence, e)
		}
		if time.Since(start) != 500*time.Millisecond {
			t.Fatal("pacing interval", time.Since(start))
		}
		// A waiting picture request is cancellable, and does not pin a sample.
		c.Close()
		synctest.Wait()
		if time.Since(start) != 500*time.Millisecond {
			t.Fatal("close waited for pace")
		}
	})
}

func TestPacingGenericRateChangesAndReset(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		live, unsupported, broken, wantReset bool
		elapsed                              time.Duration
	}{
		{"live", true, false, false, false, time.Second},
		{"unsupported cooldown", true, true, false, false, time.Second},
		{"unsupported reopen", true, true, false, true, 3 * time.Second},
		{"no setter reopen", false, false, false, true, 3 * time.Second},
		{"driver failure reset", true, false, true, true, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &rateFixture{live: tc.live, unsupported: tc.unsupported, broken: tc.broken}
				cfg := ServerConfig{VideoProvider: p, VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{}}
				g := genericEncoder{rate: newRateController(cfg)}
				defer g.close()
				pixels := solid(t, 64, 48, 1)
				sz := pixels.Bounds().Size()
				encode := func(seq uint64, reset bool) VideoPacket {
					t.Helper()
					b, e := g.encode(context.Background(), cfg, media.AV1, sz, seq, time.Now(), pixels, nil, image.Rectangle{}, reset, MaxVideoBytes, 0)
					if e != nil {
						t.Fatal(e)
					}
					v, e := parseNegotiatedVideoPacket(b, frame.DefaultMaxPixels, seq-1, media.AV1)
					if e != nil {
						t.Fatal(e)
					}
					return v
				}
				if v := encode(1, true); !v.Reset || !v.Keyframe {
					t.Fatal(v)
				}
				g.rate.bitrate = 1_000_000
				time.Sleep(100 * time.Millisecond)
				if v := encode(2, false); v.Reset {
					t.Fatal("early reset")
				}
				time.Sleep(tc.elapsed - 100*time.Millisecond)
				v := encode(3, false)
				if v.Reset != tc.wantReset || v.Keyframe != tc.wantReset {
					t.Fatalf("reset/keyframe = %v/%v, want %v", v.Reset, v.Keyframe, tc.wantReset)
				}
				wantRate := int64(1_000_000)
				if tc.unsupported && !tc.wantReset {
					wantRate = 4_000_000
				}
				if p.actual.Load() != wantRate || p.opens.Load() != 1+pacingBool(tc.wantReset) {
					t.Fatalf("actual=%d opens=%d", p.actual.Load(), p.opens.Load())
				}
			})
		})
	}
}
func pacingBool(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func TestPacingJPEGQualityStillValid(t *testing.T) {
	old := solid(t, 256, 256, 0)
	next := old.Clone()
	rng := rand.New(rand.NewPCG(99, 42))
	for i := 0; i < len(next.Pix); i += 4 {
		next.Pix[i] = byte(rng.IntN(256))
		next.Pix[i+1] = byte(rng.IntN(256))
		next.Pix[i+2] = byte(rng.IntN(256))
		next.Pix[i+3] = 255
	}
	f := frame.AsPixelFrame(frame.Frame{Buffer: next, Sequence: 2})
	var lengths []int
	for _, quality := range []int{80, 55} {
		p, e := prepareRasterQuality(f, old, []image.Rectangle{next.Bounds()}, MaxVideoBytes, quality)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = parseRasterUpdate(p[visualHeader:], frame.DefaultMaxPixels, MaxVideoBytes); e != nil {
			t.Fatal(e)
		}
		lengths = append(lengths, len(p))
	}
	t.Logf("JPEG synthetic noise quality 80/55: %d/%d bytes", lengths[0], lengths[1])
	if lengths[1] >= lengths[0] {
		t.Fatal(lengths)
	}
}

func TestPacingHysteresisAndBounds(t *testing.T) {
	r := newRateController(ServerConfig{VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{MinFPS: 10, MinBitrate: 600_000, MinJPEGQuality: 65}})
	now := time.Unix(86400, 0)
	observe := func(d, gap time.Duration, bytes, credit int, lossy bool) {
		start := now.Add(gap)
		now = start.Add(d)
		r.observe(start, start, now, bytes, credit, lossy)
	}
	observe(time.Millisecond, 0, 10000, 1, true)
	observe(200*time.Millisecond, 0, 10000, 1, true)
	observe(time.Millisecond, 0, 10000, 1, true)
	if r.bitrate != 4_000_000 || r.fps != 30 || r.quality != 80 {
		t.Fatal("one-off pressure changed settings")
	}
	for i := 0; i < 30; i++ {
		observe(200*time.Millisecond, 0, 100000, 1, false)
	}
	if r.fps != 10 || r.bitrate != 4_000_000 || r.quality != 80 {
		t.Fatal("exact update altered quality or missed FPS floor", r.fps, r.bitrate, r.quality)
	}
	// Fixed latency on a tiny input does not suggest bitrate capacity.
	for i := 0; i < 10; i++ {
		observe(200*time.Millisecond, 0, 512, 1, true)
	}
	if r.bitrate != 4_000_000 || r.quality != 80 {
		t.Fatal("tiny writes inferred throughput")
	}
	for i := 0; i < 30; i++ {
		observe(400*time.Millisecond, 0, 50000, 1, true)
	}
	if r.fps != 10 || r.bitrate != 600_000 || r.quality != 65 {
		t.Fatal("floors", r.fps, r.bitrate, r.quality)
	}
	for i := 0; i < 100; i++ {
		observe(time.Millisecond, 2*time.Second, 50000, 0, true)
	}
	if r.fps != 10 || r.bitrate != 600_000 || r.quality != 65 {
		t.Fatal("idle samples probed bitrate")
	}
	for i := 0; i < 500; i++ {
		observe(time.Millisecond, 100*time.Millisecond, 50000, 1, true)
	}
	if r.fps != 30 || r.bitrate != 4_000_000 || r.quality != 80 {
		t.Fatal("ceilings", r.fps, r.bitrate, r.quality)
	}
}

func TestPacingCodecPressureDoesNotInferLinkRate(t *testing.T) {
	r := newRateController(ServerConfig{VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{}})
	now := time.Unix(86400, 0)
	for i := 0; i < 60; i++ {
		start := now
		r.codecTime = 75 * time.Millisecond
		writeStart := start.Add(r.codecTime)
		now = writeStart.Add(time.Millisecond)
		r.observe(start, writeStart, now, 20000, 1, true)
	}
	if r.fps >= 20 || r.fps < 10 || r.bitrate != 4_000_000 || r.quality != 80 {
		t.Fatalf("codec-only pressure: fps=%f bitrate=%d quality=%d", r.fps, r.bitrate, r.quality)
	}
}

// A rate-limited reopen inside an already-active video ROI is allowed to reset
// its predictive stream, but must not throw away or contaminate exact pixels.
func TestPacingRegionReopenKeepsExactBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		p := &rateFixture{}
		cfg := ServerConfig{VideoProvider: p, VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{}}
		s := NewServer(nil, cfg)
		n := normalized(FeatureHybridVisual|FeatureRegionVisual|FeatureCodecAV1, 0, 0)
		enc := FrameEncoder{MaxPixels: n.pixels, MaxPayload: n.limit - visualHeader}
		c := Client{n: n, decoder: FrameDecoder{MaxPixels: n.pixels, MaxPayload: n.limit}}
		base := solid(t, 128, 96, 10)
		bf := frame.AsPixelFrame(frame.Frame{Buffer: base, Sequence: 1, Time: time.Now()})
		initial, e := enc.Encode(bf, 0)
		if e != nil {
			t.Fatal(e)
		}
		update, e := wrapVisual(VisualLossless, initial, n.limit)
		if e != nil {
			t.Fatal(e)
		}
		first, e := c.applyVisual(update)
		if e != nil {
			t.Fatal(e)
		}
		c.visualMode, c.visualSeq = first.Mode, first.Sequence()
		h := hybridState{mode: VisualLossless, seq: 1, previous: bf, codec: media.AV1, generic: genericEncoder{rate: newRateController(cfg)}}
		defer h.close()
		roi := image.Rect(32, 16, 96, 80)
		for i := 0; i < 2; i++ {
			if i > 0 {
				h.generic.rate.bitrate = 1_000_000
				time.Sleep(3 * time.Second)
			}
			b := base.Clone()
			for y := roi.Min.Y; y < roi.Max.Y; y++ {
				for x := roi.Min.X; x < roi.Max.X; x++ {
					b.Row(y, x, 1)[0] = byte(50 + i)
				}
			}
			b.Pix[0] = byte(100 + i)
			f := frame.AsPixelFrame(frame.Frame{Buffer: b, Sequence: uint64(i + 2), Time: time.Now()})
			body, e := s.prepareRegion(ctx, &h, enc, f, frame.SurfaceFrame{}, []image.Rectangle{roi, image.Rect(0, 0, 1, 1)}, roi, n.limit)
			if e != nil {
				t.Fatal(e)
			}
			v, e := c.applyVisual(body)
			if e != nil || !v.Reset || v.Mode != VisualRegion || !v.Video.Keyframe || v.Region != roi {
				t.Fatal(v.Mode, v.Reset, e)
			}
			if v.Frame.Buffer.Pix[0] != b.Pix[0] || !bytes.Equal(v.Frame.Buffer.Row(roi.Min.Y, roi.Min.X, roi.Dx()), base.Row(roi.Min.Y, roi.Min.X, roi.Dx())) {
				t.Fatal("exact substrate changed by codec reset")
			}
			h.setRegion(f, roi)
			c.visualMode, c.visualSeq = v.Mode, v.Sequence()
			c.visualClock.accept(v.Video)
		}
		if p.opens.Load() != 2 {
			t.Fatal("expected keyframe reopen", p.opens.Load())
		}
	})
}

func TestPacingCreditStarvationOnlyReducesCadence(t *testing.T) {
	r := newRateController(ServerConfig{VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{}})
	now := time.Unix(86400, 0)
	for i := 0; i < 30; i++ {
		now = now.Add(120 * time.Millisecond)
		r.beginPicture(now)
		end := now.Add(time.Millisecond)
		r.observe(now, now, end, 20000, 0, true)
		now = end
	}
	if r.fps >= 20 || r.bitrate != 4_000_000 || r.quality != 80 {
		t.Fatalf("request cadence changed bitrate or did not change fps: %f/%d/%d", r.fps, r.bitrate, r.quality)
	}
}

type pacingLegacyEncoder struct {
	*hybridFixtureEncoder
	bitrate   int
	updates   int
	setterErr error
}

func (e *pacingLegacyEncoder) SetBitrate(ctx context.Context, rate int) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e.setterErr != nil {
		return e.setterErr
	}
	e.bitrate = rate
	e.updates++
	return nil
}

func TestPacingLegacyLiveSetterPreservesH264Stream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		key, delta := testAU(t)
		var resets, frames, closed atomic.Int32
		legacy := &pacingLegacyEncoder{hybridFixtureEncoder: &hybridFixtureEncoder{key: key, delta: delta, reset: &resets, frames: &frames, closed: &closed}, bitrate: 4_000_000}
		cfg := ServerConfig{VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) { return legacy, nil }}
		s := NewServer(nil, cfg)
		h := hybridState{generic: genericEncoder{rate: newRateController(cfg)}}
		defer h.close()
		f := frame.AsPixelFrame(frame.Frame{Buffer: solid(t, 64, 48, 1), Sequence: 1, Time: time.Now()})
		b, e := s.prepareHybridVideo(ctx, &h, f, frame.SurfaceFrame{}, MaxVideoBytes)
		if e != nil || b[visualHeader+16] != 1 || legacy.updates != 0 {
			t.Fatalf("initial encode: updates=%d err=%v", legacy.updates, e)
		}
		h.mode = VisualH264
		h.generic.rate.bitrate = 1_000_000
		time.Sleep(time.Second)
		f.Sequence = 2
		f.Time = time.Now()
		b, e = s.prepareHybridVideo(ctx, &h, f, frame.SurfaceFrame{}, MaxVideoBytes)
		if e != nil || b[visualHeader+16] != 0 || legacy.updates != 1 || legacy.bitrate != 1_000_000 || resets.Load() != 1 || frames.Load() != 2 {
			t.Fatalf("live legacy updates=%d bitrate=%d resets=%d frames=%d err=%v", legacy.updates, legacy.bitrate, resets.Load(), frames.Load(), e)
		}
		// No declared initial budget means no attempt to change the settings
		// of a caller-owned legacy factory, even if its encoder has a setter.
		binding := legacyRateBinding{}
		if _, e = binding.encode(ctx, h.generic.rate, 0, legacy, func() ([]byte, error) { return delta, nil }); e != nil || legacy.updates != 1 {
			t.Fatal("inferred legacy bitrate", e)
		}
		// An unsupported setter leaves the current encoder usable, rather
		// than reopening the same fixed legacy factory at the wrong rate.
		legacy.setterErr = video.ErrUnsupported
		if _, e = binding.encode(ctx, h.generic.rate, 4_000_000, legacy, func() ([]byte, error) { return delta, nil }); e != nil || !binding.disabled {
			t.Fatal("unsupported legacy setter", e)
		}
	})
}

type pacingGenerationSource struct {
	*memory.Desktop
	mu         sync.Mutex
	generation uint64
}

func (s *pacingGenerationSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ch, e := s.Snapshot(ctx)
	p := frame.AsPixelFrame(f)
	p.Generation = s.generation
	return p, ch, e
}
func TestSameSizeHybridGenerationRestartsExactBaseline(t *testing.T) {
	mem, _ := memory.New(solid(t, 64, 48, 10))
	defer mem.Close()
	s := &pacingGenerationSource{Desktop: mem, generation: 1}
	ctx, c := connectMulti(t, s, ServerConfig{Hybrid: &AdaptiveVideoPolicy{}, AllowJPEG: true}, FeatureHybridVisual|FeatureVisualRaster, nil)
	v, e := c.NextVisual(ctx)
	if e != nil || v.Mode != VisualLossless || !v.Reset {
		t.Fatal(v.Mode, v.Reset, e)
	}
	s.mu.Lock()
	s.generation = 2
	e = mem.Publish(solid(t, 64, 48, 10))
	s.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	v, e = c.NextVisual(ctx)
	if e != nil || v.Mode != VisualLossless || !v.Reset || v.Frame.Sequence != 2 || v.Frame.DamageBase != 0 {
		t.Fatal(v.Mode, v.Reset, v.Frame.Sequence, v.Frame.DamageBase, e)
	}
}

func TestPacingLongWritesAreNotIdle(t *testing.T) {
	r := newRateController(ServerConfig{VideoFPS: 30, VideoBitrate: 4_000_000, Pacing: &PacingPolicy{MinFPS: 5}})
	now := time.Unix(1000, 0)
	for i := 0; i < 6; i++ {
		start := now
		now = now.Add(1300 * time.Millisecond)
		r.observe(start, start, now, 180000, 1, true)
	}
	if r.fps >= 30 || r.bitrate >= 4_000_000 || r.quality >= 80 {
		t.Fatalf("sustained long blocking bypassed control: fps=%v rate=%d q=%d", r.fps, r.bitrate, r.quality)
	}
	// Long idle gaps with small responsive writes do not create a new
	// congestion streak or pretend to measure higher link capacity.
	q, rate := r.quality, r.bitrate
	for i := 0; i < 20; i++ {
		now = now.Add(5 * time.Second)
		start := now
		now = now.Add(time.Millisecond)
		r.observe(start, start, now, 128, 0, true)
	}
	if r.quality != q || r.bitrate != rate {
		t.Fatal("idle gap changed quality estimate")
	}
}

func TestPacingPictureLatencyBudget(t *testing.T) {
	r := newRateController(ServerConfig{Pacing: &PacingPolicy{TargetPictureLatency: 120 * time.Millisecond}})
	// Tiny writes/one delay do not enable earlier lossy entry.
	r.observePictureBudget(time.Second, 512, false)
	r.observePictureBudget(400*time.Millisecond, 50_000, false)
	if r.jpegEntryBudget() != normalJPEGEntryBytes {
		t.Fatal("single blocked write changed picture policy")
	}
	r.observePictureBudget(20*time.Millisecond, 5000, false)
	r.observePictureBudget(400*time.Millisecond, 50_000, false)
	if r.jpegEntryBudget() != normalJPEGEntryBytes {
		t.Fatal("separated pressure enabled budget")
	}
	r.observePictureBudget(400*time.Millisecond, 50_000, false)
	got := r.jpegEntryBudget()
	if got < 8<<10 || got > 15_000 {
		t.Fatalf("1Mbps approximate budget %d", got)
	}
	for range 8 {
		r.observePictureBudget(time.Millisecond, 100, false)
	}
	if r.jpegEntryBudget() != got {
		t.Fatal("tiny writes incorrectly restored quality")
	}
	for range 8 {
		r.observePictureBudget(20*time.Millisecond, 10000, false)
	}
	if r.jpegEntryBudget() != normalJPEGEntryBytes {
		t.Fatal("healthy writes failed to restore normal budget")
	}
	r.observePictureBudget(400*time.Millisecond, 50_000, false)
	r.observePictureBudget(400*time.Millisecond, 50_000, true)
	if r.jpegEntryBudget() != normalJPEGEntryBytes {
		t.Fatal("idle did not clear old congestion")
	}
	r = newRateController(ServerConfig{Pacing: &PacingPolicy{}})
	for range 10 {
		r.observePictureBudget(time.Second, 100_000, false)
	}
	if r.jpegEntryBudget() != normalJPEGEntryBytes {
		t.Fatal("default policy changed")
	}
}

// A real Session/decoder over a constrained stream: each dense 192x192
// sample fits under the normal 128 KiB threshold, yet is too expensive on
// the weak link. The new opt-in can use JPEG, then refine the final frame.
func TestPacingPictureLatencyNegotiatedVisual(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		disable, override, lossy bool
	}{{"default", false, false, true}, {"disabled", true, false, false}, {"peer-opt-in", true, true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				base := solid(t, 192, 192, 0)
				d, err := memory.New(base)
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				a, b := net.Pipe()
				link := &rateLink{Conn: a}
				link.bitsPerSecond.Store(1_000_000)
				p := &PacingPolicy{DisablePictureLatency: tc.disable}

				cfg := ServerConfig{TrustedStream: true, AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, Pacing: p}
				done := make(chan error, 1)
				go func() { done <- NewServer(d, cfg).ServeConn(ctx, link) }()
				defer func() { b.Close(); <-done }()
				c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeaturePictureLatency})
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				nextJPEGTestVisual(t, ctx, c, VisualLossless)
				if !c.Features().Has(FeaturePictureLatency) {
					t.Fatal("picture latency control was not negotiated")
				}
				if tc.override {
					if err = c.SetPictureLatency(ctx, 120*time.Millisecond); err != nil {
						t.Fatal(err)
					}
				}
				var last *frame.Buffer
				var u VisualUpdate
				lossy := 0
				for i := range 8 {
					last = noisyVisual(base, base.Bounds(), uint64(i+1))
					if err = d.Publish(last); err != nil {
						t.Fatal(err)
					}
					u, err = c.NextVisual(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if u.Mode == VisualRaster {
						lossy++
					}
				}
				if (lossy > 0) != tc.lossy {
					t.Fatalf("lossy=%d expected=%v", lossy, tc.lossy)
				}
				if tc.lossy {
					repaired := nextJPEGTestVisual(t, ctx, c, VisualLossless)
					if repaired.Sequence() != u.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, last.Pix) {
						t.Fatal("idle repair did not match the final generation")
					}
					if err = c.SetPictureLatency(ctx, 0); err != nil {
						t.Fatal(err)
					}
					for i := range 3 {
						if err = d.Publish(noisyVisual(base, base.Bounds(), uint64(20+i))); err != nil {
							t.Fatal(err)
						}
						nextJPEGTestVisual(t, ctx, c, VisualLossless)
					}
				}
			})
		})
	}
}

func TestPacingLatencyObjectiveQualityBudget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy PacingPolicy
		want   int
	}{
		{"normal", PacingPolicy{}, 55},
		{"latency", PacingPolicy{TargetPictureLatency: 120 * time.Millisecond}, 40},
		{"custom-floor", PacingPolicy{TargetPictureLatency: 120 * time.Millisecond, MinJPEGQuality: 65}, 65},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRateController(ServerConfig{Pacing: &tc.policy})
			now := time.Unix(1000, 0)
			for range 20 {
				start := now
				now = now.Add(800 * time.Millisecond)
				r.observe(start, start, now, 100_000, 1, true)
			}
			if r.jpegQuality(0) != tc.want {
				t.Fatalf("quality %d, want %d", r.jpegQuality(0), tc.want)
			}
		})
	}
}

func TestPacingBudgetAdaptsAbruptGoodputDrop(t *testing.T) {
	r := newRateController(ServerConfig{Pacing: &PacingPolicy{TargetPictureLatency: 120 * time.Millisecond}})
	// A large LAN write was expensive enough to be a pressure sample, but
	// its old 20 Mbps estimate must not mask the following 1 Mbps write.
	r.observePictureBudget(200*time.Millisecond, 400_000, false)
	if r.jpegEntryBudget() != normalJPEGEntryBytes {
		t.Fatal("single normal sample changed budget")
	}
	r.observePictureBudget(time.Second, 125_000, false)
	if got := r.jpegEntryBudget(); got > 15_000 || got < 8<<10 {
		t.Fatalf("stale LAN budget %d", got)
	}
}

func TestConfiguredJPEGCaps(t *testing.T) {
	for _, q := range []int{20, 80, 95} {
		r := newRateController(ServerConfig{JPEGQuality: q, Pacing: &PacingPolicy{MinJPEGQuality: 55}})
		if r.jpegQuality(0) != q || r.maxQuality != q || r.minQuality > q {
			t.Fatal(q, r)
		}
		var fixed *rateController
		if fixed.jpegQuality(q) != q {
			t.Fatal(q)
		}
		now := time.Now()
		r.quality = r.minQuality
		for i := 0; i < 240; i++ {
			start := now.Add(time.Duration(i) * 50 * time.Millisecond)
			r.observe(start, start, start.Add(time.Millisecond), 5000, 1, true)
			if r.quality > q {
				t.Fatal("cap exceeded", q, r.quality)
			}
		}
		if r.quality != q {
			t.Fatal("did not recover to configured ceiling", q, r.quality)
		}
	}
}

// A large non-scroll update need not block the first visible picture while
// the transport learns its capacity. The latency objective chooses a much
// smaller mixed raster candidate immediately; with no objective, retain
// the sustained-motion threshold.
func TestLatencyObjectiveAvoidsFirstLargeExactPicture(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target time.Duration
		want   VisualMode
	}{
		{"responsive", 120 * time.Millisecond, VisualRaster},
		{"no objective", 0, VisualLossless},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := solid(t, 640, 384, 12)
				cfg := ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, Pacing: &PacingPolicy{TargetPictureLatency: tc.target}}
				ctx, d, c, _ := connectJPEGTest(t, base, cfg, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster|FeatureRetainedExact, nil)
				nextJPEGTestVisual(t, ctx, c, VisualLossless)
				next := noisyVisual(base, image.Rect(128, 0, 640, 384), 99)
				got := publishJPEGTestVisual(t, ctx, d, c, next, tc.want)
				if got.Sequence() != 2 {
					t.Fatalf("wrong acquisition: %d", got.Sequence())
				}
				if tc.want == VisualRaster {
					repair := nextJPEGTestVisual(t, ctx, c, VisualLossless)
					if repair.Sequence() != 2 || !bytes.Equal(repair.Frame.Buffer.Pix, next.Pix) {
						t.Fatal("exact idle repair did not retain current image")
					}
				}
			})
		})
	}
}

type resolutionRecorder struct{ scales []int }

func (r *resolutionRecorder) SetAdaptiveOutputScale(_ context.Context, scale int) error {
	r.scales = append(r.scales, scale)
	return nil
}

func TestAdaptiveResolutionRequiresSustainedLossyDeliveryPressure(t *testing.T) {
	cfg := ServerConfig{AllowJPEG: true, Pacing: &PacingPolicy{MinOutputScale: 70}}
	r := newRateController(cfg)
	rec := &resolutionRecorder{}
	r.resolutionSink = rec
	r.resolutionSize = image.Pt(1920, 1080)
	now := time.Unix(200, 0)
	observe := func(bytes int, elapsed time.Duration, lossy bool) {
		now = now.Add(elapsed + 50*time.Millisecond)
		r.observe(now.Add(-elapsed), now.Add(-elapsed), now, bytes, 2, lossy)
	}
	// Many slow, exact text/copy updates must never lower resolution.
	for i := 0; i < 8; i++ {
		observe(128<<10, 500*time.Millisecond, false)
	}
	if r.resolution.Scale() != 100 {
		t.Fatal("exact mode reduced resolution")
	}
	// Fast small updates and slow pure RTT do not trigger a resolution cut.
	r.budgetBad, r.budgetGood, r.writeGoodput = 0, 0, 0
	for i := 0; i < 8; i++ {
		observe(1024, 300*time.Millisecond, true)
	}
	if r.resolution.Scale() != 100 {
		t.Fatal("tiny samples reduced resolution")
	}
	for i := 0; i < 8; i++ {
		observe(128<<10, 600*time.Millisecond, true)
	}
	if r.resolution.Scale() != 70 {
		t.Fatal("sustained pressure did not lower to configured floor", r.resolution.Scale())
	}
	if err := r.applyResolution(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(rec.scales) != 1 || rec.scales[0] != 70 {
		t.Fatal(rec.scales)
	}
	if err := r.applyResolution(t.Context()); err != nil || len(rec.scales) != 1 {
		t.Fatal("duplicate update", err)
	}
	r.resolution.Restore(now)
	if err := r.applyResolution(t.Context()); err != nil || len(rec.scales) != 2 || rec.scales[1] != 100 {
		t.Fatal("not restored", rec.scales, err)
	}
}
