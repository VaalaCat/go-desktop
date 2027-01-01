package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
)

type hybridFixtureEncoder struct {
	key, delta            []byte
	reset, frames, closed *atomic.Int32
	fail                  bool
}

func (e *hybridFixtureEncoder) Encode(_ context.Context, _ frame.Frame, reset bool) ([]byte, error) {
	e.frames.Add(1)
	if e.fail {
		return nil, errors.New("injected codec failure")
	}
	if reset {
		e.reset.Add(1)
		return bytes.Clone(e.key), nil
	}
	return bytes.Clone(e.delta), nil
}
func (e *hybridFixtureEncoder) Close() error { e.closed.Add(1); return nil }
func testAU(t *testing.T) ([]byte, []byte) {
	t.Helper()
	b, err := os.ReadFile("../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+4 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 {
			k := i + 2
			if b[k] == 0 {
				k++
			}
			if b[k] == 1 && b[k+1]&31 == 1 {
				key, delta := b[:i], b[i:]
				if err = h264.ValidateStart(key); err != nil {
					t.Fatal(err)
				}
				return key, delta
			}
		}
	}
	t.Fatal("missing delta AU")
	return nil, nil
}
func solid(t *testing.T, w, h int, v byte) *frame.Buffer {
	t.Helper()
	b, err := frame.New(w, h, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(b.Pix); i += 4 {
		b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = v, v+5, v+10, 255
	}
	return b
}
func connectHybrid(t *testing.T, d *memory.Desktop, cfg ServerConfig) (context.Context, *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	a, b := net.Pipe()
	cfg.TrustedStream = true
	done := make(chan error, 1)
	go func() { done <- NewServer(d, cfg).ServeConn(ctx, fragmentedConn{a}) }()
	c, err := Connect(ctx, fragmentedConn{b}, ClientConfig{TrustedStream: true, Requested: FeatureHybridVisual | FeatureFrames | FeatureInput})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("server didn't stop")
		}
	})
	return ctx, c
}
func TestHybridOrderedSwitchIdleRepairAndOldPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key, delta := testAU(t)
		first := solid(t, 320, 180, 0)
		d, err := memory.New(first)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		var resets, frames, closed atomic.Int32
		cfg := ServerConfig{Hybrid: &AdaptiveVideoPolicy{EnterFraction: .25, ExitFraction: .1, EnterFrames: 1, IdleRepair: 50 * time.Millisecond}, AllowInput: true, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
			return &hybridFixtureEncoder{key: key, delta: delta, reset: &resets, frames: &frames, closed: &closed}, nil
		}}
		ctx, c := connectHybrid(t, d, cfg)
		if !c.Features().Has(FeatureHybridVisual) || c.Features().Has(FeatureFrames) {
			t.Fatal(c.Features())
		}
		a, err := c.NextVisual(ctx)
		if err != nil || a.Mode != VisualLossless || !a.Reset || !bytes.Equal(a.Frame.Buffer.Pix, first.Pix) {
			t.Fatal(a.Mode, err)
		}
		b := solid(t, 320, 180, 50)
		if err = d.Publish(b); err != nil {
			t.Fatal(err)
		}
		v, err := c.NextVisual(ctx)
		if err != nil || v.Mode != VisualH264 || !v.Reset || !bytes.Equal(v.Video.AnnexB, key) {
			t.Fatal(v.Mode, err)
		}
		cc := solid(t, 320, 180, 90)
		if err = d.Publish(cc); err != nil {
			t.Fatal(err)
		}
		w, err := c.NextVisual(ctx)
		if err != nil || w.Mode != VisualH264 || w.Reset || !bytes.Equal(w.Video.AnnexB, delta) {
			t.Fatal(w.Mode, err)
		}
		// No producer frame after video: the same acquisition must be repaired
		// exactly, no duplicate/stale-frame rejection, no external wake required.
		rep, err := c.NextVisual(ctx)
		if err != nil || rep.Mode != VisualLossless || !rep.Reset || rep.Sequence() != w.Sequence() || !bytes.Equal(rep.Frame.Buffer.Pix, cc.Pix) {
			t.Fatal(rep.Mode, err)
		}
		dd := cc.Clone()
		dd.Pix[0] ^= 8
		if err = d.Publish(dd); err != nil {
			t.Fatal(err)
		}
		u, err := c.NextVisual(ctx)
		if err != nil || u.Mode != VisualLossless || u.Reset || !bytes.Equal(u.Frame.Buffer.Pix, dd.Pix) || !bytes.Equal(rep.Frame.Buffer.Pix, cc.Pix) {
			t.Fatal(u.Mode, err)
		}
		if resets.Load() != 1 || frames.Load() != 2 || closed.Load() != 1 {
			t.Fatal(resets.Load(), frames.Load(), closed.Load())
		}
		// Re-entering must create new decoder context/IDR.
		if err = d.Publish(b); err != nil {
			t.Fatal(err)
		}
		v, err = c.NextVisual(ctx)
		if err != nil || v.Mode != VisualH264 || !v.Video.Reset || resets.Load() != 2 {
			t.Fatal(v, err, resets.Load())
		}
		oldD, _ := memory.New(first)
		defer oldD.Close()
		oldCtx, old := connectHybrid(t, oldD, ServerConfig{})
		x, err := old.NextVisual(oldCtx)
		if err != nil || old.Features().Has(FeatureHybridVisual) || x.Mode != VisualLossless || !bytes.Equal(x.Frame.Buffer.Pix, first.Pix) {
			t.Fatal(x.Mode, err)
		}
		t.Log("ordered exact -> IDR -> delta -> exact idle repair at same sequence -> exact delta -> IDR; legacy fallback")
	})
}
func TestHybridEncoderFailureReturnsExactAndBacksOff(t *testing.T) {
	key, delta := testAU(t)
	first := solid(t, 320, 180, 10)
	d, _ := memory.New(first)
	defer d.Close()
	var r, f, cl atomic.Int32
	ctx, c := connectHybrid(t, d, ServerConfig{Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
		return &hybridFixtureEncoder{key: key, delta: delta, reset: &r, frames: &f, closed: &cl, fail: true}, nil
	}})
	if _, err := c.NextVisual(ctx); err != nil {
		t.Fatal(err)
	}
	for _, v := range []byte{90, 160} {
		b := solid(t, 320, 180, v)
		d.Publish(b)
		u, err := c.NextVisual(ctx)
		if err != nil || u.Mode != VisualLossless || !bytes.Equal(u.Frame.Buffer.Pix, b.Pix) {
			t.Fatal(u.Mode, err)
		}
	}
	if f.Load() != 1 || cl.Load() != 1 {
		t.Fatal(f.Load(), cl.Load())
	}
}
func TestHybridScrollExactFullAreaMove(t *testing.T) {
	b, _ := frame.New(320, 180, 0)
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := b.Row(y, x, 1)
			p[0] = byte(y*3 + x)
			p[1] = byte(y*x + 7)
			p[2] = byte(y)
			p[3] = 255
		}
	}
	d, _ := memory.New(b)
	defer d.Close()
	key, delta := testAU(t)
	var r, f, cl atomic.Int32
	ctx, c := connectHybrid(t, d, ServerConfig{Hybrid: &AdaptiveVideoPolicy{EnterFraction: .1, EnterFrames: 1}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
		return &hybridFixtureEncoder{key: key, delta: delta, reset: &r, frames: &f, closed: &cl}, nil
	}})
	if _, err := c.NextVisual(ctx); err != nil {
		t.Fatal(err)
	}
	next := b.Clone()
	for y := 0; y < next.Height-8; y++ {
		copy(next.Row(y, 0, next.Width), b.Row(y+8, 0, b.Width))
	}
	for y := next.Height - 8; y < next.Height; y++ {
		for x := 0; x < next.Width; x++ {
			copy(next.Row(y, x, 1), []byte{2, 3, 4, 255})
		}
	}
	d.Publish(next)
	u, err := c.NextVisual(ctx)
	if err != nil || u.Mode != VisualLossless || !bytes.Equal(u.Frame.Buffer.Pix, next.Pix) || f.Load() != 0 {
		t.Fatal(u.Mode, err, f.Load())
	}
	// Explicitly force full-area coarse hint; exact encoder must exploit
	// copy plus repair rather than encode a huge full-screen image.
	p, err := (FrameEncoder{EnableCopy: true, EnableFill: true, EnableGradient: true}).EncodeAgainst(
		frame.PixelFrame{Buffer: next, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{next.Bounds()}},
		frame.AsPixelFrame(frame.Frame{Buffer: b, Sequence: 1}))
	if err != nil || p[1]&frameFullFlag != 0 || len(p) > 200 {
		t.Fatal(len(p), err)
	}
	t.Logf("full-screen exact scroll wire payload %d bytes", len(p))
}
func TestHybridRejectBadTransition(t *testing.T) {
	key, _ := testAU(t)
	c := Client{n: negotiation{pixels: 100000, limit: MaxPayloadBytes}, decoder: FrameDecoder{}, visualMode: VisualLossless, visualSeq: 3}
	p := make([]byte, 4+20+len(key))
	p[0] = byte(VisualH264)
	binary.BigEndian.PutUint32(p[4:], 320)
	binary.BigEndian.PutUint32(p[8:], 180)
	binary.BigEndian.PutUint64(p[12:], 4)
	copy(p[24:], key)
	if _, err := c.applyVisual(p); err == nil {
		t.Fatal("video without reset accepted")
	}
	p[20] = 1
	if _, err := c.applyVisual(p); err != nil {
		t.Fatal(err)
	}
	// A delta lossless payload after video is not a repair.
	c.visualMode = VisualH264
	c.visualSeq = 4
	f := solid(t, 320, 180, 1)
	payload, err := (FrameEncoder{}).Encode(frame.PixelFrame{Buffer: f, Sequence: 5, DamageBase: 4, Damage: []image.Rectangle{image.Rect(0, 0, 2, 2)}}, 4)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := wrapVisual(VisualLossless, payload, MaxPayloadBytes)
	if _, err = c.applyVisual(wire); err == nil {
		t.Fatal("lossy baseline used as lossless delta")
	}
}

type pairedFixture struct {
	*memory.Desktop
	released, separate atomic.Int32
}

func (p *pairedFixture) SnapshotSurface(context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	p.separate.Add(1)
	return frame.SurfaceFrame{}, nil, errors.New("separate capture is forbidden in paired fixture")
}
func (p *pairedFixture) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	f, ch, err := p.Desktop.Snapshot(ctx)
	if err != nil {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, err
	}
	s, err := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceBGRA, Size: f.Buffer.Bounds().Size()}, f.Sequence, nil, func() { p.released.Add(1) })
	return frame.AsPixelFrame(f), frame.SurfaceFrame{Surface: s, Sequence: f.Sequence, Time: f.Time}, ch, err
}

type pairedFixtureEncoder struct {
	key   []byte
	calls *atomic.Int32
}

func (e pairedFixtureEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	err := f.Surface.Use(ctx, func(_ frame.SurfaceDesc, h any) error {
		if h != f.Sequence {
			return errors.New("mismatched acquisition")
		}
		e.calls.Add(1)
		return nil
	})
	return e.key, err
}
func (e pairedFixtureEncoder) Close() error { return nil }
func TestNativeHybridUsesCoherentLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := solid(t, 320, 180, 0)
		mem, _ := memory.New(first)
		defer mem.Close()
		d := &pairedFixture{Desktop: mem}
		key, _ := testAU(t)
		var calls atomic.Int32
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- NewServer(d, ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 20 * time.Millisecond}, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
				return pairedFixtureEncoder{key, &calls}, nil
			}}).ServeConn(ctx, a)
		}()
		c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureHybridVisual | FeatureFrames})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { c.Close(); <-done }()
		if _, err = c.NextVisual(ctx); err != nil {
			t.Fatal(err)
		}
		dense := solid(t, 320, 180, 100)
		mem.Publish(dense)
		v, err := c.NextVisual(ctx)
		if err != nil || v.Mode != VisualH264 || calls.Load() != 1 || d.separate.Load() != 0 {
			t.Fatal(v, err, calls.Load(), d.separate.Load())
		}
		rep, err := c.NextVisual(ctx)
		if err != nil || rep.Mode != VisualLossless || rep.Sequence() != v.Sequence() || d.released.Load() < 3 || d.separate.Load() != 0 {
			t.Fatal(rep.Mode, err, d.released.Load())
		}
		t.Log("coherent CPU/native lease; no second capture and native references released before wire response")
	})
}

func TestHybridResizeClosesVideoContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := solid(t, 320, 180, 1)
		d, _ := memory.New(first)
		defer d.Close()
		key, delta := testAU(t)
		var r, f, cl atomic.Int32
		ctx, c := connectHybrid(t, d, ServerConfig{Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
			return &hybridFixtureEncoder{key: key, delta: delta, reset: &r, frames: &f, closed: &cl}, nil
		}})
		if _, err := c.NextVisual(ctx); err != nil {
			t.Fatal(err)
		}
		d.Publish(solid(t, 320, 180, 60))
		v, err := c.NextVisual(ctx)
		if err != nil || v.Mode != VisualH264 {
			t.Fatal(v.Mode, err)
		}
		b := solid(t, 352, 200, 100)
		d.Publish(b)
		repaired, err := c.NextVisual(ctx)
		if err != nil || repaired.Mode != VisualLossless || !repaired.Reset || repaired.Size() != image.Pt(352, 200) || !bytes.Equal(repaired.Frame.Buffer.Pix, b.Pix) || cl.Load() != 1 {
			t.Fatal(repaired.Mode, err, cl.Load())
		}
	})
}

func TestRetainedExactRepairAcrossVideo(t *testing.T) {
	for _, old := range []bool{false, true} {
		name := "new"
		if old {
			name = "old"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key, delta := testAU(t)
				a := solid(t, 320, 180, 40)
				for y := 0; y < a.Height; y++ {
					for x := 0; x < a.Width; x++ {
						p := a.Row(y, x, 1)
						p[0] = byte(x*x + y)
						p[1] = byte(y*x + 31)
						p[2] = byte(x + y*7)
					}
				}
				d, _ := memory.New(a)
				defer d.Close()
				var r, f, cl atomic.Int32
				stats := make(chan FrameEncodeStats, 20)
				cfg := ServerConfig{DisableRetainedExact: old, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 30 * time.Millisecond},
					CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
						return &hybridFixtureEncoder{key: key, delta: delta, reset: &r, frames: &f, closed: &cl}, nil
					},
					OnFrameStats: func(s FrameEncodeStats) { stats <- s }}
				ctx, c := connectHybrid(t, d, cfg)
				first, e := c.NextVisual(ctx)
				if e != nil || first.Mode != VisualLossless {
					t.Fatal(e, first.Mode)
				}
				<-stats
				if e = d.Publish(solid(t, 320, 180, 200)); e != nil {
					t.Fatal(e)
				}
				v, e := c.NextVisual(ctx)
				if e != nil || v.Mode != VisualH264 {
					t.Fatal(e, v.Mode)
				}
				target := a.Clone()
				target.Row(5, 6, 1)[0] ^= 77
				if e = d.Publish(target); e != nil {
					t.Fatal(e)
				}
				v, e = c.NextVisual(ctx)
				if e != nil || v.Mode != VisualH264 {
					t.Fatal(e, v.Mode)
				}
				repaired, e := c.NextVisual(ctx)
				if e != nil || repaired.Mode != VisualLossless || !repaired.Reset || repaired.Sequence() != v.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, target.Pix) {
					t.Fatal(e, repaired.Mode)
				}
				s := <-stats
				if old {
					if !s.Full || s.Baseline != 0 {
						t.Fatal(s)
					}
				} else {
					if s.Full || s.Baseline != first.Sequence() || s.PayloadBytes >= 1000 {
						t.Fatal(s)
					}
				}
			})
		})
	}
}

// visualReadCounter measures wire bytes delivered to the real Session client.
type visualReadCounter struct {
	net.Conn
	bytes atomic.Uint64
}

func (c *visualReadCounter) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.bytes.Add(uint64(n))
	return n, err
}

func connectJPEGTest(t *testing.T, initial *frame.Buffer, cfg ServerConfig, requested Features, codecs []media.Codec) (context.Context, *memory.Desktop, *Client, *visualReadCounter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	d, err := memory.New(initial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	a, b := net.Pipe()
	peer := &visualReadCounter{Conn: b}
	done := make(chan error, 1)
	cfg.TrustedStream = true
	go func() { done <- NewServer(d, cfg).ServeConn(ctx, a) }()
	t.Cleanup(func() {
		b.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("server did not close")
		}
	})
	c, err := Connect(ctx, peer, ClientConfig{TrustedStream: true, Requested: requested, VideoCodecs: codecs})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return ctx, d, c, peer
}

func nextJPEGTestVisual(t *testing.T, ctx context.Context, c *Client, mode VisualMode) VisualUpdate {
	t.Helper()
	u, err := c.NextVisual(ctx)
	if err != nil || u.Mode != mode {
		t.Fatalf("NextVisual = mode %d, %v; want mode %d", u.Mode, err, mode)
	}
	return u
}

func publishJPEGTestVisual(t *testing.T, ctx context.Context, d *memory.Desktop, c *Client, b *frame.Buffer, mode VisualMode) VisualUpdate {
	t.Helper()
	if err := d.Publish(b); err != nil {
		t.Fatal(err)
	}
	return nextJPEGTestVisual(t, ctx, c, mode)
}

func TestVisualRasterNegotiation(t *testing.T) {
	const jpegFeatures = FeatureFrames | FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeatureFrameAnchor
	for _, tc := range []struct {
		name                       string
		allowJPEG, legacy, generic bool
		requested                  Features
		want                       Features
		codec                      media.Codec
		mode                       VisualMode
		legacyOpens                int32
	}{
		{name: "JPEG only", allowJPEG: true, requested: jpegFeatures, want: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeatureFrameAnchor, mode: VisualLossless},
		{name: "JPEG without codec ignores legacy", allowJPEG: true, legacy: true, requested: jpegFeatures, want: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeatureFrameAnchor, mode: VisualLossless},
		{name: "frames peer", allowJPEG: true, requested: FeatureFrames, want: FeatureFrames | FeatureFrameAnchor, mode: VisualLossless},
		{name: "JPEG requires hybrid", allowJPEG: true, requested: FeatureFrames | FeatureVisualRaster, want: FeatureFrames | FeatureFrameAnchor, mode: VisualLossless},
		{name: "host denies JPEG with no encoder", requested: jpegFeatures, want: FeatureFrames | FeatureFrameAnchor, mode: VisualLossless},
		{name: "legacy H264 without JPEG", allowJPEG: true, legacy: true, requested: FeatureFrames | FeatureHybridVisual, want: FeatureHybridVisual | FeatureRetainedExact | FeatureFrameAnchor, codec: media.H264, mode: VisualH264, legacyOpens: 1},
		{name: "selected codec has priority over JPEG", allowJPEG: true, generic: true, requested: jpegFeatures, want: FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeatureFrameAnchor, codec: media.H265, mode: VisualVideo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ServerConfig{AllowJPEG: tc.allowJPEG, Hybrid: &AdaptiveVideoPolicy{}}
			var legacyOpens, resets, frames, closed atomic.Int32
			if tc.legacy {
				key, delta := testAU(t)
				cfg.CPUVideoEncoder = func(context.Context, image.Point) (h264.Encoder, error) {
					legacyOpens.Add(1)
					return &hybridFixtureEncoder{key: key, delta: delta, reset: &resets, frames: &frames, closed: &closed}, nil
				}
			}
			var codecs []media.Codec
			if tc.generic {
				cfg.VideoProvider = &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true}}}
				codecs = []media.Codec{media.H265}
			}
			ctx, d, c, _ := connectJPEGTest(t, solid(t, 320, 180, 3), cfg, tc.requested, codecs)
			const mask = jpegFeatures
			if got := c.Features() & mask; got != tc.want || c.VideoCodec() != tc.codec {
				t.Fatalf("negotiated %#x and %q, want %#x and %q", got, c.VideoCodec(), tc.want, tc.codec)
			}
			nextJPEGTestVisual(t, ctx, c, VisualLossless)
			for i, v := range []byte{40, 80, 120} {
				mode := VisualLossless
				if i == 2 {
					mode = tc.mode
				}
				publishJPEGTestVisual(t, ctx, d, c, solid(t, 320, 180, v), mode)
			}
			if got := legacyOpens.Load(); got != tc.legacyOpens {
				t.Fatalf("legacy opens = %d, want %d", got, tc.legacyOpens)
			}
		})
	}
}

// noisyVisual draws incompressible pixels in r and leaves everything outside intact.
func noisyVisual(b *frame.Buffer, r image.Rectangle, seed uint64) *frame.Buffer {
	b = b.Clone()
	random := rand.New(rand.NewPCG(seed, 1))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := b.Row(y, r.Min.X, r.Dx())
		for i := 0; i < len(row); i += 4 {
			binary.LittleEndian.PutUint32(row[i:], random.Uint32()|0xff000000)
		}
	}
	return b
}

func TestHybridRasterAfterVideo(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		allowRasterAfterVideo, retainedExact bool
		videoMode, firstSmallUpdate          VisualMode
	}{
		{"full video with retained exact", true, true, VisualVideo, VisualRaster},
		{"full video without retained exact", true, false, VisualVideo, VisualRaster},
		{"old client", false, true, VisualVideo, VisualLossless},
		{"region video", true, true, VisualRegion, VisualLossless},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				base := solid(t, 640, 384, 12)
				d, err := memory.New(base)
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				capture, err := engine.Open(ctx, startupCursorProvider{d}, desktop.Spec{})
				if err != nil {
					t.Fatal(err)
				}
				defer capture.Close()
				view := capture.AttachScaledViewport(true)
				defer view.Close()

				provider := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true}}}
				cfg := ServerConfig{TrustedStream: true, AllowJPEG: true, VideoProvider: provider,
					Hybrid:               &AdaptiveVideoPolicy{Region: &RegionVideoPolicy{}},
					Pacing:               &PacingPolicy{TargetPictureLatency: 60 * time.Millisecond},
					DisableRetainedExact: !tc.retainedExact,
				}
				if tc.videoMode == VisualRegion {
					cfg.Hybrid.Region.EnterFrames = 1
				}
				a, b := net.Pipe()
				preview := &testPreviewLane{limit: 32 << 10, changed: make(chan struct{}), packets: make(chan []byte, 64), done: make(chan struct{})}
				done := make(chan error, 1)
				go func() { done <- NewServer(view, cfg).ServeLanes(ctx, Lanes{Control: a, Preview: preview}) }()
				defer func() { b.Close(); <-done }()
				features := FeatureFrames | FeatureHybridVisual | FeatureVisualRaster | FeatureRegionVisual | FeatureOutputSize | FeatureRetainedExact
				if tc.allowRasterAfterVideo {
					features |= FeatureRasterAfterVideo
				}
				c, err := ConnectLanes(ctx, Lanes{Control: b, Preview: preview}, ClientConfig{
					TrustedStream: true, Requested: features, VideoCodecs: []media.Codec{media.H265},
					PictureWindow: 8, PictureBytesTarget: 256 << 10,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if c.Features().Has(FeatureRasterAfterVideo) != tc.allowRasterAfterVideo || c.Features().Has(FeatureRetainedExact) != tc.retainedExact {
					t.Fatalf("unexpected negotiated features: %#x", c.Features())
				}
				next := func() VisualUpdate {
					t.Helper()
					for {
						u, err := c.NextVisual(ctx)
						if err != nil {
							t.Fatalf("NextVisual: %v", err)
						}
						if u.Mode != VisualPreview {
							return u
						}
					}
				}
				publish := func(b *frame.Buffer) VisualUpdate {
					t.Helper()
					if err := d.Publish(b); err != nil {
						t.Fatal(err)
					}
					return next()
				}
				initial := next()
				if initial.Mode != VisualLossless {
					t.Fatalf("initial mode %v", initial.Mode)
				}
				motion := base.Bounds()
				if tc.videoMode == VisualRegion {
					motion = image.Rect(256, 128, 576, 320)
				}
				var videoFrame *frame.Buffer
				var update VisualUpdate
				for seed := uint64(1); seed <= 3; seed++ {
					videoFrame = noisyVisual(base, motion, seed)
					update = publish(videoFrame)
				}
				if update.Mode != tc.videoMode {
					t.Fatalf("motion mode %v; want %v", update.Mode, tc.videoMode)
				}
				if tc.videoMode == VisualVideo {
					// Most of the picture returns to the exact baseline, so the
					// retained repair can use a wire delta instead of a full frame.
					videoFrame = noisyVisual(base, image.Rect(256, 128, 512, 320), 4)
					if u := publish(videoFrame); u.Mode != VisualVideo {
						t.Fatalf("last motion mode %v; want full video", u.Mode)
					}
				}
				final := noisyVisual(videoFrame, image.Rect(0, 0, 128, 128), 4)
				update = publish(final)
				if update.Mode != tc.firstSmallUpdate {
					t.Fatalf("first small update mode %v; want %v", update.Mode, tc.firstSmallUpdate)
				}
				if update.Mode == VisualRaster {
					seq := update.Sequence()
					update = next()
					if update.Sequence() != seq {
						t.Fatalf("idle repair sequence %d; want %d", update.Sequence(), seq)
					}
					wantBase := uint64(0)
					if tc.retainedExact {
						wantBase = initial.Sequence()
					}
					if update.Frame.DamageBase != wantBase {
						t.Fatalf("idle repair baseline %d; want %d", update.Frame.DamageBase, wantBase)
					}
				}
				if update.Mode != VisualLossless || !update.Reset || !bytes.Equal(update.Frame.Buffer.Pix, final.Pix) {
					t.Fatalf("non-exact repair: mode %v, reset %v", update.Mode, update.Reset)
				}
				if tc.videoMode == VisualRegion {
					// Neither changed area is large enough to start a new video region.
					patches := noisyVisual(final, image.Rect(0, 0, 128, 192), 5)
					patches = noisyVisual(patches, image.Rect(384, 0, 512, 192), 6)
					update = publish(patches)
					if update.Mode != VisualRaster {
						t.Fatalf("mode after ROI repair %v; want raster", update.Mode)
					}
				}
			})
		})
	}
}

func TestEncoderFailureAfterNegotiation(t *testing.T) {
	t.Run("keeps JPEG through two encoding failures", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := solid(t, 640, 384, 12)
			p := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true}}}
			p.fail.Store(true)
			ctx, d, c, _ := connectJPEGTest(t, base, ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, VideoProvider: p, DisablePacing: true}, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster|FeatureRetainedExact, []media.Codec{media.H265})
			nextJPEGTestVisual(t, ctx, c, VisualLossless)
			seed := uint64(0)
			publish := func(mode VisualMode, opens int32) VisualUpdate {
				t.Helper()
				seed++
				u := publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, base.Bounds(), seed), mode)
				if got := p.opens.Load(); got != opens {
					t.Fatalf("frame %d: encoder opens = %d, want %d", seed, got, opens)
				}
				return u
			}
			publish(VisualLossless, 0)
			publish(VisualLossless, 0)
			publish(VisualLossless, 1)
			publish(VisualLossless, 1)
			publish(VisualRaster, 1)
			for _, opens := range []int32{1, 2} {
				// Keep producing motion so the prefetched request cannot reach idle repair.
				for i := 0; i < 9; i++ {
					time.Sleep(200 * time.Millisecond)
					publish(VisualRaster, opens)
				}
				time.Sleep(200*time.Millisecond - time.Nanosecond)
				publish(VisualRaster, opens)
				time.Sleep(time.Nanosecond)
				if opens == 1 {
					publish(VisualRaster, 2)
				} else {
					p.fail.Store(false)
					v := publish(VisualVideo, 3)
					if !v.Reset || !v.Video.Keyframe {
						t.Fatal("video did not resume at a keyframe")
					}
				}
			}
		})
	})

	for _, tc := range []struct {
		name      string
		roi, jpeg bool
	}{
		{"full screen", false, true},
		{"ROI", true, true},
		{"without JPEG", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := solid(t, 640, 384, 12)
				damage := base.Bounds()
				policy := &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 30 * time.Millisecond}
				requested := FeatureFrames | FeatureHybridVisual | FeatureRetainedExact
				if tc.roi {
					policy.EnterFraction = .75
					policy.Region = &RegionVideoPolicy{EnterFrames: 1, MinSavings: -1}
					requested |= FeatureRegionVisual
					damage = image.Rect(128, 96, 448, 288)
				}
				if tc.jpeg {
					requested |= FeatureVisualRaster
				}
				p := &multiFixture{caps: []video.Capability{{Codec: media.H265, Encode: true}}}
				p.fail.Store(true)
				ctx, d, c, _ := connectJPEGTest(t, base, ServerConfig{AllowJPEG: true, Hybrid: policy, VideoProvider: p}, requested, []media.Codec{media.H265})
				nextJPEGTestVisual(t, ctx, c, VisualLossless)
				publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, damage, 1), VisualLossless)
				if p.opens.Load() != 1 {
					t.Fatal("the negotiated encoder was not tried")
				}
				p.fail.Store(false)
				publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, damage, 2), VisualLossless)
				last := noisyVisual(base, damage, 3)
				mode := VisualLossless
				if tc.jpeg {
					mode = VisualRaster
				}
				u := publishJPEGTestVisual(t, ctx, d, c, last, mode)
				if p.opens.Load() != 1 {
					t.Fatal("the encoder reopened before its backoff expired")
				}
				if tc.jpeg && !tc.roi {
					repaired := nextJPEGTestVisual(t, ctx, c, VisualLossless)
					if !repaired.Reset || repaired.Sequence() != u.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, last.Pix) {
						t.Fatal("JPEG idle repair during encoder backoff was not exact")
					}
					return
				}
				if tc.roi {
					for i := 1; i <= 9; i++ {
						time.Sleep(200 * time.Millisecond)
						publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, damage, uint64(i+10)), VisualRaster)
					}
					time.Sleep(200 * time.Millisecond)
				} else {
					time.Sleep(2 * time.Second)
				}
				mode = VisualVideo
				if tc.roi {
					b := noisyVisual(base, damage, 7)
					restored := publishJPEGTestVisual(t, ctx, d, c, b, VisualLossless)
					if !restored.Reset || !bytes.Equal(restored.Frame.Buffer.Pix, b.Pix) {
						t.Fatal("ROI did not restore the exact background before retry")
					}
					mode = VisualRegion
				}
				b := noisyVisual(base, damage, 8)
				v := publishJPEGTestVisual(t, ctx, d, c, b, mode)
				if p.opens.Load() != 2 || !v.Reset || !v.Video.Keyframe {
					t.Fatalf("video did not reopen at a keyframe: opens %d reset %v packet keyframe %v", p.opens.Load(), v.Reset, v.Video.Keyframe)
				}
				if tc.roi {
					repaired := nextJPEGTestVisual(t, ctx, c, VisualLossless)
					if !repaired.Reset || repaired.Sequence() != v.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, b.Pix) {
						t.Fatal("ROI idle repair was not exact")
					}
				}
			})
		})
	}
}

func TestVisualRasterRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, err := os.Open(filepath.Join(runtime.GOROOT(), "src", "image", "testdata", "video-001.jpeg"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		photo, err := jpeg.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		const width, height = 1920, 1080
		base := solid(t, width, height, 0)
		ctx, d, c, wire := connectJPEGTest(t, base, ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{IdleRepair: 30 * time.Millisecond}}, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster|FeatureRetainedExact, nil)
		nextJPEGTestVisual(t, ctx, c, VisualLossless)
		start := wire.bytes.Load()
		var reference int
		var last *frame.Buffer
		var u VisualUpdate
		for i := 0; i < 60; i++ {
			// Rotate the chroma of the standard-library photo, then tile it.
			angle := float64(i) * math.Pi / 5
			sine, cosine := math.Sincos(angle)
			size := photo.Bounds().Size()
			chroma := image.NewRGBA(image.Rectangle{Max: size})
			for y := 0; y < size.Y; y++ {
				for x := 0; x < size.X; x++ {
					v := color.YCbCrModel.Convert(photo.At(x, y)).(color.YCbCr)
					cb, cr := float64(v.Cb)-128, float64(v.Cr)-128
					r, g, b := color.YCbCrToRGB(v.Y, byte(max(0, min(255, 128+cb*cosine-cr*sine))), byte(max(0, min(255, 128+cb*sine+cr*cosine))))
					chroma.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
				}
			}
			picture := image.NewRGBA(image.Rect(0, 0, width, height))
			last, err = frame.New(width, height, 0)
			if err != nil {
				t.Fatal(err)
			}
			for y := 0; y < height; y++ {
				for x := 0; x < width; x++ {
					v := chroma.RGBAAt(x%size.X, y%size.Y)
					j := 4 * (y*width + x)
					last.Pix[j], last.Pix[j+1], last.Pix[j+2], last.Pix[j+3] = v.B, v.G, v.R, 255
					picture.Pix[j], picture.Pix[j+1], picture.Pix[j+2], picture.Pix[j+3] = v.R, v.G, v.B, 255
				}
			}
			// Phase-one reference: 1024-pixel tiles, PNG for small tiles, quality-80 JPEG otherwise.
			for y := 0; y < height; y += 1024 {
				for x := 0; x < width; x += 1024 {
					tile := image.Rect(x, y, min(x+1024, width), min(y+1024, height))
					var out bytes.Buffer
					if tile.Dx()*tile.Dy() <= 128*128 {
						encoder := png.Encoder{CompressionLevel: png.BestSpeed}
						err = encoder.Encode(&out, picture.SubImage(tile))
					} else {
						err = jpeg.Encode(&out, picture.SubImage(tile), &jpeg.Options{Quality: 80})
					}
					if err != nil {
						t.Fatal(err)
					}
					reference += out.Len()
				}
			}
			mode := VisualRaster
			if i < 2 {
				mode = VisualLossless
			}
			u = publishJPEGTestVisual(t, ctx, d, c, last, mode)
		}
		motionEnd := wire.bytes.Load()
		motionBytes := motionEnd - start
		startRepair := time.Now()
		repaired := nextJPEGTestVisual(t, ctx, c, VisualLossless)
		repairBytes := wire.bytes.Load() - motionEnd
		t.Logf("motion average %.1f B vs reference %.1f B (%.3fx); static repair %d B in %v", float64(motionBytes)/60, float64(reference)/60, float64(motionBytes)/float64(reference), repairBytes, time.Since(startRepair))
		if float64(motionBytes) > float64(reference)*1.5 {
			t.Fatalf("motion wire bytes %d exceed 1.5 × reference %d", motionBytes, reference)
		}
		if !repaired.Reset || repaired.Sequence() != u.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, last.Pix) || time.Since(startRepair) != 250*time.Millisecond {
			t.Fatal("static JPEG repair did not restore the same sequence and exact pixels after 250 ms")
		}
	})
}

func TestVisualRasterTransitions(t *testing.T) {
	t.Run("128 KiB resets the entry streak", func(t *testing.T) {
		const threshold = 128 << 10
		var h hybridState
		for i, bytes := range []int{threshold + 1, threshold + 1, threshold, threshold + 1, threshold + 1, threshold + 1} {
			if got := h.observeJPEGEntry(bytes); got != (i == 5) {
				t.Fatalf("candidate %d (%d bytes): enter JPEG = %t", i+1, bytes, got)
			}
		}
	})

	t.Run("one changed column omits unchanged tiles", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			base := solid(t, 1920, 1080, 12)
			ctx, d, c, wire := connectJPEGTest(t, base, ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}}, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster, nil)
			nextJPEGTestVisual(t, ctx, c, VisualLossless)
			for _, seed := range []uint64{1, 2} {
				publishJPEGTestVisual(t, ctx, d, c, noisyVisual(base, base.Bounds(), seed), VisualLossless)
			}
			last := noisyVisual(base, base.Bounds(), 3)
			publishJPEGTestVisual(t, ctx, d, c, last, VisualRaster)
			next := last.Clone()
			for y := 0; y < next.Height; y++ {
				next.Row(y, 100, 1)[0] ^= 0xff
			}
			before := wire.bytes.Load()
			u := publishJPEGTestVisual(t, ctx, d, c, next, VisualRaster)
			want := []image.Rectangle{image.Rect(0, 0, 1024, 1024), image.Rect(0, 1024, 1024, 1080)}
			got := make([]image.Rectangle, 0, len(u.Raster.Rects))
			for _, tile := range u.Raster.Rects {
				got = append(got, tile.Rect)
			}
			t.Logf("one changed column: %d B across %d tiles", wire.bytes.Load()-before, len(got))
			if !slices.Equal(got, want) {
				t.Fatalf("JPEG tiles = %v, want %v", got, want)
			}
			// A new acquisition can advertise damage while retaining identical pixels.
			start := time.Now()
			repaired := publishJPEGTestVisual(t, ctx, d, c, next, VisualLossless)
			if time.Since(start) != 250*time.Millisecond || repaired.Sequence() != u.Sequence() || !repaired.Reset || !bytes.Equal(repaired.Frame.Buffer.Pix, next.Pix) {
				t.Fatal("unchanged acquisition did not wait for exact idle repair")
			}
		})
	})

	for _, tc := range []struct {
		name     string
		retained bool
	}{
		{"scroll then idle without retained exact", false},
		{"third small change repairs from retained exact", true},
		{"resize forces full repair despite retained exact", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := solid(t, 320, 240, 10)
				area := image.Rect(0, 0, 320, 200)
				request := FeatureFrames | FeatureHybridVisual | FeatureVisualRaster
				if tc.retained {
					request |= FeatureRetainedExact
				}
				motionFrame := noisyVisual
				if !tc.retained {
					base = solid(t, 640, 384, 10)
					area = image.Rect(0, 0, 640, 256)
					motionFrame = func(base *frame.Buffer, area image.Rectangle, seed uint64) *frame.Buffer {
						b := noisyVisual(base, area, seed)
						for y := area.Min.Y; y < area.Max.Y; y++ {
							row := b.Row(y, area.Min.X, area.Dx())
							for i := 0; i < len(row); i += 4 {
								row[i+1], row[i+2] = row[i], row[i]
							}
						}
						return b
					}
				}
				ctx, d, c, _ := connectJPEGTest(t, base, ServerConfig{AllowJPEG: true, DisableRetainedExact: !tc.retained, Hybrid: &AdaptiveVideoPolicy{}}, request, nil)
				nextJPEGTestVisual(t, ctx, c, VisualLossless)
				publishJPEGTestVisual(t, ctx, d, c, motionFrame(base, area, 1), VisualLossless)
				before := motionFrame(base, area, 2)
				lastExact := publishJPEGTestVisual(t, ctx, d, c, before, VisualLossless)
				last := motionFrame(base, area, 3)
				jpegUpdate := publishJPEGTestVisual(t, ctx, d, c, last, VisualRaster)
				if c.decoder.last.Sequence != lastExact.Sequence() || jpegUpdate.Frame.Buffer != nil {
					t.Fatal("JPEG was installed as an exact frame")
				}
				var repaired VisualUpdate
				var wantBaseline uint64
				switch tc.name {
				case "scroll then idle without retained exact":
					display := image.NewRGBA(base.Bounds())
					for y := 0; y < base.Height; y++ {
						for x := 0; x < base.Width; x++ {
							p := lastExact.Frame.Buffer.Row(y, x, 1)
							display.SetRGBA(x, y, color.RGBA{R: p[2], G: p[1], B: p[0], A: 255})
						}
					}
					applyJPEG := func(u VisualUpdate, expected *frame.Buffer) {
						for _, tile := range u.Raster.Rects {
							pixels, err := tile.Decode()
							if err != nil {
								t.Fatal(err)
							}
							draw.Draw(display, tile.Rect, pixels, pixels.Bounds().Min, draw.Src)
						}
						for y := 0; y < expected.Height; y++ {
							for x := 0; x < expected.Width; x++ {
								p := expected.Row(y, x, 1)
								got := display.RGBAAt(x, y)
								tolerance := 0
								if image.Pt(x, y).In(area) {
									tolerance = 48 // Quality-80 error on the grayscale test pattern.
								}
								if delta := max(math.Abs(float64(got.R)-float64(p[2])), math.Abs(float64(got.G)-float64(p[1])), math.Abs(float64(got.B)-float64(p[0]))); delta > float64(tolerance) || got.A != p[3] {
									t.Fatalf("sequence %d: display differs from source at (%d,%d) by %.0f (tolerance %d)", u.Sequence(), x, y, delta, tolerance)
								}
							}
						}
					}
					applyJPEG(jpegUpdate, last)
					for i, patch := range []image.Rectangle{image.Rect(16, 80, 40, 104), image.Rect(420, 144, 455, 176)} {
						last = motionFrame(last, patch, uint64(i+4))
						applyJPEG(publishJPEGTestVisual(t, ctx, d, c, last, VisualRaster), last)
					}
					scrolled := last.Clone()
					const shift = 16
					for y := 0; y < area.Max.Y-shift; y++ {
						copy(scrolled.Row(y, 0, area.Dx()), last.Row(y+shift, 0, area.Dx()))
					}
					u := publishJPEGTestVisual(t, ctx, d, c, scrolled, VisualRaster)
					applyJPEG(u, scrolled)
					last = scrolled
					repaired = nextJPEGTestVisual(t, ctx, c, VisualLossless)
					if repaired.Sequence() != u.Sequence() {
						t.Fatal("idle repair did not reuse the last JPEG sequence")
					}
				case "third small change repairs from retained exact":
					for i := 0; i < 2; i++ {
						last = last.Clone()
						last.Pix[0] ^= 1
						publishJPEGTestVisual(t, ctx, d, c, last, VisualRaster)
					}
					// Exactly 32,768 changed pixels break the small-change streak.
					last = last.Clone()
					for y := 0; y < 128; y++ {
						row := last.Row(y, 0, 256)
						for x := 0; x < 256; x++ {
							row[4*x] ^= 1
						}
					}
					publishJPEGTestVisual(t, ctx, d, c, last, VisualRaster)
					for i := 1; i <= 3; i++ {
						last = last.Clone()
						last.Pix[4*i] ^= 1
						mode := VisualRaster
						if i == 3 {
							mode = VisualLossless
						}
						repaired = publishJPEGTestVisual(t, ctx, d, c, last, mode)
					}
					wantBaseline = lastExact.Sequence()
				case "resize forces full repair despite retained exact":
					last = solid(t, 352, 256, 80)
					repaired = publishJPEGTestVisual(t, ctx, d, c, last, VisualLossless)
				}
				if !repaired.Reset || repaired.Frame.DamageBase != wantBaseline || !bytes.Equal(repaired.Frame.Buffer.Pix, last.Pix) {
					t.Fatalf("repair: reset=%t baseline=%d (want %d); exact=%t", repaired.Reset, repaired.Frame.DamageBase, wantBaseline, bytes.Equal(repaired.Frame.Buffer.Pix, last.Pix))
				}
			})
		})
	}

	for _, tc := range []string{"code scroll", "solid window drag"} {
		t.Run(tc, func(t *testing.T) {
			b := solid(t, 320, 240, 12)
			if tc == "code scroll" {
				for y := 0; y < b.Height; y++ {
					for x := 0; x < b.Width; x++ {
						if (x/7+y/3)%9 == 3 && y%12 < 8 {
							copy(b.Row(y, x, 1), []byte{220, 210, 200, 255})
						}
					}
				}
			}
			ctx, d, c, _ := connectJPEGTest(t, b, ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}}, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster, nil)
			nextJPEGTestVisual(t, ctx, c, VisualLossless)
			for i := 1; i <= 5; i++ {
				next := b.Clone()
				if tc == "code scroll" {
					for y := 0; y < next.Height-12; y++ {
						copy(next.Row(y, 0, next.Width), b.Row(y+12, 0, b.Width))
					}
				} else {
					for y := 30 + 5*i; y < 210+5*i; y++ {
						for x := 10 + 10*i; x < 230+10*i; x++ {
							copy(next.Row(y, x, 1), []byte{80, 75, 70, 255})
						}
					}
				}
				v := publishJPEGTestVisual(t, ctx, d, c, next, VisualLossless)
				if !bytes.Equal(v.Frame.Buffer.Pix, next.Pix) {
					t.Fatal("exact visual changed pixels")
				}
				if tc == "code scroll" {
					b = next
				}
			}
		})
	}
}

// The exact desktop path inside a hybrid connection must use the same
// retained seed as an exact-only session. Speculative lossy candidates must
// not change the committed exact reference.
func TestHybridExactAnchorRestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _ := frame.New(640, 360, 0)
		for y := 0; y < a.Height; y++ {
			for x := 0; x < a.Width; x++ {
				q := a.Row(y, x, 1)
				q[0], q[1], q[2], q[3] = byte(x*7+y/4), byte(x/4+y*3), byte(x+y/4), 255
			}
		}
		stats := make(chan FrameEncodeStats, 16)
		cfg := ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, OnFrameStats: func(s FrameEncodeStats) { stats <- s }}
		ctx, d, c, _ := connectJPEGTest(t, a, cfg, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster, nil)
		if !c.Features().Has(FeatureFrameAnchor | FeatureAnchorSpans | FeatureRetainedExact) {
			t.Fatal("hybrid exact anchor not negotiated", c.Features())
		}
		first := nextJPEGTestVisual(t, ctx, c, VisualLossless)
		if c.decoder.anchor.Sequence != first.Sequence() {
			t.Fatal("missing exact seed")
		}
		<-stats
		b := frameCodecPatch(a, image.Rect(40, 48, 104, 88), 27)
		v := publishJPEGTestVisual(t, ctx, d, c, b, VisualLossless)
		if !bytes.Equal(v.Frame.Buffer.Pix, b.Pix) {
			t.Fatal("changed frame")
		}
		<-stats
		v = publishJPEGTestVisual(t, ctx, d, c, a, VisualLossless)
		if !bytes.Equal(v.Frame.Buffer.Pix, a.Pix) {
			t.Fatal("restored frame")
		}
		st := <-stats
		used := false
		for _, r := range st.Rects {
			if r.Mode == "anchor" {
				used = true
			}
		}
		if !used || c.decoder.anchor.Sequence != first.Sequence() {
			t.Fatalf("no retained anchor use: %#v", st.Rects)
		}
	})
}

func TestHybridNoRetainedExactDisablesAnchor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := solid(t, 320, 180, 1)
		cfg := ServerConfig{AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, DisableRetainedExact: true}
		ctx, _, c, _ := connectJPEGTest(t, base, cfg, FeatureFrames|FeatureHybridVisual|FeatureVisualRaster, nil)
		if c.Features()&(FeatureFrameAnchor|FeatureAnchorSpans|FeatureRetainedExact) != 0 {
			t.Fatal("retained anchor negotiated without retained exact")
		}
		nextJPEGTestVisual(t, ctx, c, VisualLossless)
		if c.decoder.anchor.Buffer != nil {
			t.Fatal("unnegotiated seed retained")
		}
	})
}

func TestVisualPauseResume(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", change), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			source, err := memory.New(solid(t, 64, 48, 5))
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			a, b := net.Pipe()
			done := make(chan error, 1)
			go func() {
				done <- NewServer(source, ServerConfig{TrustedStream: true, AllowJPEG: true}).ServeConn(ctx, a)
			}()
			defer func() { b.Close(); <-done }()
			c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureHybridVisual | FeatureVisualRaster | FeatureVisualPause})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			first, err := c.NextVisual(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.SetVisualPaused(ctx, true); err != nil {
				t.Fatal(err)
			}
			if _, err = c.SetVisualPaused(ctx, true); err != nil {
				t.Fatal(err)
			}
			frames, failures := make(chan VisualUpdate, 1), make(chan error, 1)
			go func() {
				v, e := c.NextVisual(ctx)
				if e != nil {
					failures <- e
				} else {
					frames <- v
				}
			}()
			if change {
				if err = source.Publish(solid(t, 64, 48, 9)); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case v := <-frames:
				t.Fatalf("picture while paused: %v", v.Sequence())
			case err := <-failures:
				t.Fatal(err)
			case <-time.After(20 * time.Millisecond):
			}
			id, err := c.SetVisualPaused(ctx, false)
			if err != nil || id == 0 {
				t.Fatalf("resume %d %v", id, err)
			}
			same, err := c.SetVisualPaused(ctx, false)
			if err != nil || same != id {
				t.Fatalf("repeated resume %d %v", same, err)
			}
			select {
			case v := <-frames:
				if v.ResumeID != id || v.Size() != first.Size() || ((v.Sequence() != first.Sequence()) != change) {
					t.Fatalf("resumed visual %v %d %d", v.Mode, v.Sequence(), v.ResumeID)
				}
			case err := <-failures:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestVisualProtocolDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire []byte
		want string
	}{
		{"header", []byte{4, 1, 0, 0, 1}, "viewer.visual_header length=5"},
		{"raster after region", []byte{4, 0, 0, 0, 1}, "viewer.raster_transition previous=3 next=4 seq=182"},
		{"unknown mode", []byte{99, 0, 0, 0, 1}, "viewer.visual_mode previous=3 next=99 seq=182"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{n: negotiation{features: FeatureVisualRaster}, visualMode: VisualRegion, visualSeq: 182}
			_, err := c.applyVisual(tc.wire)
			if !errors.Is(err, ErrProtocol) || err.Error() != ErrProtocol.Error()+": "+tc.want {
				t.Fatalf("got %v; want %s", err, tc.want)
			}
			t.Log(err)
		})
	}
}
