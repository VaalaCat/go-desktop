package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"net"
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

type multiFixture struct {
	caps                                    []video.Capability
	opens, closes, frames, decoded, configs atomic.Int32
	fail, failNative                        atomic.Bool
	verify                                  func(video.EncoderConfig, video.Input)
}

func (p *multiFixture) Probe(context.Context) ([]video.Capability, error) { return p.caps, nil }
func (p *multiFixture) OpenEncoder(_ context.Context, c video.EncoderConfig) (video.Encoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	p.opens.Add(1)
	return &multiEncoder{p: p, c: c}, nil
}
func (p *multiFixture) OpenDecoder(_ context.Context, c video.DecoderConfig) (video.Decoder, error) {
	c, e := c.Normalize()
	if e != nil {
		return nil, e
	}
	return &multiDecoder{p: p, c: c}, nil
}

type multiEncoder struct {
	p       *multiFixture
	c       video.EncoderConfig
	samples []media.Sample
}

func (e *multiEncoder) Send(_ context.Context, i video.Input) error {
	if e.p.fail.Load() || e.c.Native && e.p.failNative.Load() {
		return errors.New("fixture failure")
	}
	if x := i.Validate(e.c); x != nil {
		return x
	}
	if e.p.verify != nil {
		e.p.verify(e.c, i)
	}
	e.p.frames.Add(1)
	if i.ForceKeyframe {
		e.samples = append(e.samples, media.Sample{Codec: e.c.Codec, TimeScale: e.c.TimeScale, Data: []byte("test-config"), Configuration: true})
	}
	data := []byte{42}
	if i.Buffer != nil {
		data[0] = i.Buffer.Pix[0]
	}
	e.samples = append(e.samples, media.Sample{Codec: e.c.Codec, TimeScale: e.c.TimeScale, PTS: i.PTS, Data: data, Keyframe: i.ForceKeyframe, Discontinuity: i.ForceKeyframe})
	return nil
}
func (e *multiEncoder) Receive(context.Context) (media.Sample, error) {
	if len(e.samples) == 0 {
		return media.Sample{}, video.ErrAgain
	}
	s := e.samples[0]
	e.samples = e.samples[1:]
	return s, nil
}
func (e *multiEncoder) Flush(context.Context) error { return nil }
func (e *multiEncoder) Close() error                { e.p.closes.Add(1); return nil }

type multiDecoder struct {
	p *multiFixture
	c video.DecoderConfig
	s *media.Sample
}

func (d *multiDecoder) Send(_ context.Context, s media.Sample) error {
	if s.Configuration {
		if !bytes.Equal(s.Data, []byte("test-config")) {
			return ErrProtocol
		}
		d.p.configs.Add(1)
		return nil
	}
	d.s = &s
	return nil
}
func (d *multiDecoder) Receive(context.Context) (*video.Picture, error) {
	if d.s == nil {
		return nil, video.ErrAgain
	}
	s := d.s
	d.s = nil
	b, _ := frame.New(d.c.Size.X, d.c.Size.Y, 0)
	b.Pix[0] = s.Data[0]
	d.p.decoded.Add(1)
	return video.NewPixels(b, s.PTS, s.TimeScale, func() {})
}
func (d *multiDecoder) Flush(context.Context) error { return nil }
func (d *multiDecoder) Close() error                { return nil }

func connectMulti(t *testing.T, src desktop.Source, cfg ServerConfig, requested Features, codecs []media.Codec) (context.Context, *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	a, b := net.Pipe()
	cfg.TrustedStream = true
	done := make(chan error, 1)
	go func() { done <- NewServer(src, cfg).ServeConn(ctx, fragmentedConn{a}) }()
	c, e := Connect(ctx, fragmentedConn{b}, ClientConfig{TrustedStream: true, Requested: requested, VideoCodecs: codecs})
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	t.Cleanup(func() {
		c.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("server did not close")
		}
	})
	return ctx, c
}
func TestMultiCodecNegotiationAndVideoOnly(t *testing.T) {
	for _, codec := range []media.Codec{media.H264, media.H265, media.AV1, media.VP8, media.VP9} {
		t.Run(string(codec), func(t *testing.T) {
			d, _ := memory.New(solid(t, 64, 48, 10))
			defer d.Close()
			p := &multiFixture{caps: []video.Capability{{Codec: codec, Encode: true, Decode: true}}}
			ctx, c := connectMulti(t, d, ServerConfig{VideoProvider: p, NativeVideoOnly: true}, FeatureNativeVideo, []media.Codec{media.H265, media.AV1, media.VP8, media.VP9, media.H264})
			if c.VideoCodec() != codec || negotiatedCodec(c.Features()) != codec {
				t.Fatal(c.Features(), c.VideoCodec())
			}
			dec := CodecDecoder{Provider: p}
			defer dec.Close()
			for j, v := range []byte{10, 80} {
				if j != 0 {
					if e := d.Publish(solid(t, 64, 48, v)); e != nil {
						t.Fatal(e)
					}
				}
				packet, e := c.NextVideo(ctx)
				if e != nil || packet.Codec != codec || packet.Reset != (j == 0) || packet.Keyframe != (j == 0) || packet.TimeScale != video.DefaultTimeScale || len(packet.AnnexB) != 0 || !bytes.Equal(packet.Data, []byte{v}) {
					t.Fatal(packet, e)
				}
				pic, e := dec.Decode(ctx, packet)
				if e != nil || pic.Buffer.Pix[0] != v || pic.PTS != packet.PTS {
					t.Fatal(pic, e)
				}
				pic.Close()
			}
			if p.frames.Load() != 2 || p.decoded.Load() != 2 || p.configs.Load() != 1 || p.opens.Load() != 1 {
				t.Fatal(p.frames.Load(), p.decoded.Load(), p.configs.Load(), p.opens.Load())
			}
		})
	}
}

func TestMultiCodecPreferenceAndLegacyFallback(t *testing.T) {
	for _, mode := range []string{"preferred", "frames", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			d, _ := memory.New(solid(t, 320, 180, 0))
			defer d.Close()
			p := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true}, {Codec: media.AV1, Encode: true}}}
			cfg := ServerConfig{VideoProvider: p, VideoCodecs: []media.Codec{media.AV1, media.H265}, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1}}
			offered := []media.Codec{media.H265, media.AV1}
			var a, b, cl atomic.Int32
			if mode != "preferred" {
				offered = nil
			}
			if mode == "legacy" {
				key, delta := testAU(t)
				cfg.CPUVideoEncoder = func(context.Context, image.Point) (h264.Encoder, error) {
					return &hybridFixtureEncoder{key: key, delta: delta, reset: &a, frames: &b, closed: &cl}, nil
				}
			}
			ctx, c := connectMulti(t, d, cfg, FeatureHybridVisual|FeatureFrames, offered)
			want := media.AV1
			if mode == "frames" {
				want = ""
			}
			if mode == "legacy" {
				want = media.H264
			}
			if c.VideoCodec() != want {
				t.Fatal(c.VideoCodec(), want, c.Features())
			}
			if _, e := c.NextVisual(ctx); e != nil {
				t.Fatal(e)
			}
			if e := d.Publish(solid(t, 320, 180, 80)); e != nil {
				t.Fatal(e)
			}
			u, e := c.NextVisual(ctx)
			if e != nil {
				t.Fatal(e)
			}
			switch mode {
			case "preferred":
				if u.Mode != VisualVideo || u.Video.Codec != want || len(u.Video.Data) == 0 {
					t.Fatal(u.Mode, u.Video)
				}
			case "frames":
				if u.Mode != VisualLossless {
					t.Fatal(u.Mode)
				}
			case "legacy":
				if u.Mode != VisualH264 || len(u.Video.AnnexB) == 0 || len(u.Video.Data) != 0 || p.opens.Load() != 0 {
					t.Fatal(u.Mode, u.Video, p.opens.Load())
				}
			}
		})
	}
}

func TestMultiCodecExactIdleAndRegionRepair(t *testing.T) {
	for _, region := range []bool{false, true} {
		for _, path := range []string{"cpu", "native", "auto"} {
			native := path != "cpu"
			name := "full"
			if region {
				name = "ROI"
			}
			if native {
				name += "-" + path
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					base := solid(t, 640, 384, 10)
					roi := image.Rect(128, 96, 448, 288)
					var src desktop.Source
					var publish func(*frame.Buffer)
					var nf *nativeClassFixture
					if native {
						nf = newNativeClassFixture(base)
						// Cleanup registered before connectMulti runs after the server exits.
						t.Cleanup(func() {
							if acquired, released := nf.leases.Load(), nf.released.Load(); acquired != released {
								t.Errorf("leases after server exit: %d acquired, %d released", acquired, released)
							}
						})
						src = nf
						publish = func(f *frame.Buffer) { nf.publish(f, frame.D3D11CaptureEvidence{CaptureID: 1}) }
					} else {
						d, _ := memory.New(base)
						defer d.Close()
						src = d
						publish = func(f *frame.Buffer) {
							if e := d.Publish(f); e != nil {
								t.Fatal(e)
							}
						}
					}
					p := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true, NativeEncode: native, NativeRegionEncode: native}}}
					p.verify = func(c video.EncoderConfig, i video.Input) {
						expected := base.Bounds().Size()
						if region {
							expected = roi.Size()
						}
						if c.Size != expected || c.Native != native {
							t.Errorf("unexpected encode config %+v", c)
						}
						if region && native && (c.Region != roi || c.SourceSize != base.Bounds().Size() || i.Buffer != nil || i.Surface == nil) {
							t.Errorf("not native crop %v %+v", c, i)
						}
					}
					policy := &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 25 * time.Millisecond}
					requested := FeatureHybridVisual | FeatureFrames
					if region {
						policy.Region = &RegionVideoPolicy{EnterFrames: 1, MinSavings: -1}
						requested |= FeatureRegionVisual
					}
					ctx, c := connectMulti(t, src, ServerConfig{VideoProvider: p, VideoNative: path == "native", Hybrid: policy}, requested, []media.Codec{media.H265})
					first, e := c.NextVisual(ctx)
					if e != nil || first.Mode != VisualLossless {
						t.Fatal(first.Mode, e)
					}
					var latest *frame.Buffer
					for j, k := range []byte{80, 160} {
						if region {
							latest = base.Clone()
							for y := roi.Min.Y; y < roi.Max.Y; y++ {
								for x := roi.Min.X; x < roi.Max.X; x++ {
									b := latest.Row(y, x, 1)
									b[0], b[1], b[2] = byte(x)+k, byte(y)+k, k+70
								}
							}
							latest.Pix[0] = k
						} else {
							latest = solid(t, 640, 384, k)
						}
						publish(latest)
						u, e := c.NextVisual(ctx)
						expected := VisualVideo
						if region {
							expected = VisualRegion
						}
						if e != nil || u.Mode != expected || u.Reset != (j == 0) || u.Video.Codec != media.H265 {
							t.Fatal(u.Mode, u.Video, e)
						}
						if region {
							if u.Region != roi || u.Frame.Buffer.Pix[0] != k || u.Frame.Buffer.Row(roi.Min.Y, roi.Min.X, 1)[0] != base.Row(roi.Min.Y, roi.Min.X, 1)[0] {
								t.Fatal("wrong exact background")
							}
						}
					}
					rep, e := c.NextVisual(ctx)
					if e != nil || rep.Mode != VisualLossless || !rep.Reset || !bytes.Equal(rep.Frame.Buffer.Pix, latest.Pix) {
						t.Fatal(rep.Mode, rep.Reset, e)
					}
					if p.opens.Load() != 1 || p.frames.Load() != 2 || p.closes.Load() != 1 {
						t.Fatal("encoder lifetime", p.opens.Load(), p.frames.Load(), p.closes.Load())
					}
					if nf != nil {
						// Only the single visual worker can hold the next paired acquisition.
						// The other outstanding reply is encoded bytes, not a surface lease.
						nf.mu.Lock()
						outstanding := nf.leases.Load() - nf.released.Load()
						nf.mu.Unlock()
						if outstanding < 0 || outstanding > 1 {
							t.Fatalf("unexpected outstanding surface leases: %d", outstanding)
						}
					}
				})
			})
		}
	}
}

func TestMultiCodecNativeOnlyNoCPUReadback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newNativeClassFixture(solid(t, 64, 48, 0))
		p := &multiFixture{caps: []video.Capability{{Codec: media.AV1, Encode: true, NativeEncode: true}}}
		p.verify = func(c video.EncoderConfig, i video.Input) {
			if i.Buffer != nil || i.Surface == nil || !c.Native {
				t.Error("CPU path used")
			}
		}
		ctx, c := connectMulti(t, d, ServerConfig{VideoProvider: p, VideoNative: true, NativeVideoOnly: true}, FeatureNativeVideo, []media.Codec{media.AV1})
		if _, e := c.NextVideo(ctx); e != nil {
			t.Fatal(e)
		}
		synctest.Wait()
		d.publish(solid(t, 64, 48, 40), frame.D3D11CaptureEvidence{CaptureID: 1})
		if _, e := c.NextVideo(ctx); e != nil {
			t.Fatal(e)
		}
		synctest.Wait()
		// Each prefetched request also probes the current acquisition once while
		// waiting for a new sequence. Only the two new acquisitions are encoded.
		if d.cpu.Load() != 0 || p.frames.Load() != 2 || d.native.Load() != 4 || d.released.Load() != 4 {
			t.Fatal(d.cpu.Load(), p.frames.Load(), d.native.Load(), d.released.Load())
		}
	})
}

func TestMultiCodecPacketValidation(t *testing.T) {
	p := VideoPacket{Codec: media.AV1, Sequence: 9, Reset: true, Keyframe: true, Size: image.Pt(64, 48), PTS: 42, TimeScale: 90000, Data: []byte{1, 2, 3}, Config: []byte{4, 5}}
	b, e := marshalGenericVideo(p, MaxPayloadBytes)
	if e != nil {
		t.Fatal(e)
	}
	got, e := parseNegotiatedVideoPacket(b, frame.DefaultMaxPixels, 0, media.AV1)
	if e != nil || !bytes.Equal(got.Data, p.Data) || !bytes.Equal(got.Config, p.Config) || got.PTS != p.PTS {
		t.Fatal(got, e)
	}
	if _, e = parseVideoPacket(b, frame.DefaultMaxPixels, 0); e == nil {
		t.Fatal("old packet parser accepted new codec")
	}
	for _, mutate := range []func([]byte){
		func(q []byte) { q[17] = codecID(media.VP8) }, func(q []byte) { q[18] = 0 }, func(q []byte) { q[19] = 1 },
		func(q []byte) { binary.BigEndian.PutUint32(q[28:], 0) }, func(q []byte) { binary.BigEndian.PutUint32(q[32:], 0xffffffff) },
		func(q []byte) { q[16] = 0 }, func(q []byte) { q[20] = 255 },
	} {
		q := bytes.Clone(b)
		mutate(q)
		if _, e = parseNegotiatedVideoPacket(q, frame.DefaultMaxPixels, 0, media.AV1); e == nil {
			t.Fatal("bad packet accepted")
		}
	}
}

func TestMultiCodecDriverFailureRepairsExact(t *testing.T) {
	d, _ := memory.New(solid(t, 320, 180, 0))
	defer d.Close()
	p := &multiFixture{caps: []video.Capability{{Codec: media.AV1, Encode: true}}}
	ctx, c := connectMulti(t, d, ServerConfig{VideoProvider: p, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1}}, FeatureHybridVisual|FeatureFrames, []media.Codec{media.AV1})
	if _, e := c.NextVisual(ctx); e != nil {
		t.Fatal(e)
	}
	if e := d.Publish(solid(t, 320, 180, 80)); e != nil {
		t.Fatal(e)
	}
	if u, e := c.NextVisual(ctx); e != nil || u.Mode != VisualVideo {
		t.Fatal(u.Mode, e)
	}
	p.fail.Store(true)
	latest := solid(t, 320, 180, 160)
	if e := d.Publish(latest); e != nil {
		t.Fatal(e)
	}
	u, e := c.NextVisual(ctx)
	if e != nil || u.Mode != VisualLossless || !u.Reset || !bytes.Equal(u.Frame.Buffer.Pix, latest.Pix) {
		t.Fatal(u.Mode, e)
	}
	if p.closes.Load() != 1 {
		t.Fatal("encoder not closed")
	}
}
func TestMultiCodecNoNativeCropDoesNotAdvertiseRegion(t *testing.T) {
	d := newNativeClassFixture(solid(t, 640, 384, 0))
	p := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true, NativeEncode: true}}}
	_, c := connectMulti(t, d, ServerConfig{VideoProvider: p, VideoNative: true, Hybrid: &AdaptiveVideoPolicy{Region: &RegionVideoPolicy{}}}, FeatureRegionVisual|FeatureFrames, []media.Codec{media.H265})
	if c.VideoCodec() != media.H265 || c.Features().Has(FeatureRegionVisual) || !c.Features().Has(FeatureHybridVisual) {
		t.Fatal(c.Features())
	}
}

func TestCodecInputCreditRetryBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	calls := 0
	err := retryCodecInput(ctx, func() error {
		calls++
		if calls <= 3 {
			return video.ErrAgain
		}
		return nil
	})
	if err != nil || calls != 4 {
		t.Fatal(calls, err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel2()
	if err = retryCodecInput(ctx2, func() error { return video.ErrAgain }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if codecTimeout(false) != 250*time.Millisecond || codecTimeout(true) <= codecTimeout(false) {
		t.Fatal("steady frame budget changed")
	}
}

func TestAutomaticNativeVideoFallbackResetsSameNegotiatedCodec(t *testing.T) {
	for _, disable := range []bool{false, true} {
		t.Run(map[bool]string{false: "automatic", true: "cpu-opt-out"}[disable], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newNativeClassFixture(solid(t, 320, 180, 0))
				p := &multiFixture{caps: []video.Capability{{Codec: media.H264, Encode: true, NativeEncode: true}}}
				var cpu, native atomic.Int32
				p.verify = func(c video.EncoderConfig, i video.Input) {
					if c.Native {
						native.Add(1)
					} else {
						cpu.Add(1)
					}
				}
				ctx, c := connectMulti(t, d, ServerConfig{VideoProvider: p, DisableNativePreference: disable, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, EnterFraction: .1, ExitFraction: .05}}, FeatureHybridVisual|FeatureFrames, []media.Codec{media.H264})
				if v, e := c.NextVisual(ctx); e != nil || v.Mode != VisualLossless {
					t.Fatal(v.Mode, e)
				}
				d.publish(solid(t, 320, 180, 90), frame.D3D11CaptureEvidence{CaptureID: 1})
				v, e := c.NextVisual(ctx)
				if e != nil || v.Mode != VisualVideo || !v.Video.Reset || v.Video.Codec != media.H264 {
					t.Fatal(v.Mode, v.Video, e)
				}
				if disable && (native.Load() != 0 || cpu.Load() != 1) || !disable && (native.Load() != 1 || cpu.Load() != 0) {
					t.Fatal(native.Load(), cpu.Load())
				}
				p.failNative.Store(true)
				d.publish(solid(t, 320, 180, 160), frame.D3D11CaptureEvidence{CaptureID: 1})
				w, e := c.NextVisual(ctx)
				if e != nil || w.Mode != VisualVideo || w.Video.Reset == disable || w.Video.Codec != media.H264 {
					t.Fatal(w.Mode, w.Video.Reset, e)
				}
				if cpu.Load() < 1 {
					t.Fatal("no fallback")
				}
				d.publish(solid(t, 320, 180, 220), frame.D3D11CaptureEvidence{CaptureID: 1})
				z, e := c.NextVisual(ctx)
				if e != nil || z.Mode != VisualVideo || z.Video.Reset {
					t.Fatal(z.Mode, z.Video.Reset, e)
				}
			})
		})
	}
}
