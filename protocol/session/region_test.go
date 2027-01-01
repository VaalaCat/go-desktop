package session

import (
	"bytes"
	"context"
	"image"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestRegionExactOutsideOrderedAndIdleRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key, delta := testAU(t)
		base := solid(t, 640, 384, 10)
		roi := image.Rect(128, 96, 448, 288)
		d, e := memory.New(base)
		if e != nil {
			t.Fatal(e)
		}
		defer d.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		var resets, frames, closed atomic.Int32
		cfg := ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 25 * time.Millisecond, Region: &RegionVideoPolicy{EnterFrames: 1, MinSavings: -1}}, CPUVideoEncoder: func(_ context.Context, sz image.Point) (h264.Encoder, error) {
			if sz != roi.Size() {
				t.Errorf("encoder size %v vs %v", sz, roi.Size())
			}
			return &hybridFixtureEncoder{key: key, delta: delta, reset: &resets, frames: &frames, closed: &closed}, nil
		}}
		done := make(chan error, 1)
		go func() { done <- NewServer(d, cfg).ServeConn(ctx, fragmentedConn{a}) }()
		c, e := Connect(ctx, fragmentedConn{b}, ClientConfig{TrustedStream: true, Requested: FeatureRegionVisual | FeatureFrames})
		if e != nil {
			t.Fatal(e)
		}
		defer func() { c.Close(); cancel(); <-done }()
		if !c.Features().Has(FeatureRegionVisual | FeatureHybridVisual) {
			t.Fatal(c.Features())
		}
		first, e := c.NextVisual(ctx)
		if e != nil || first.Mode != VisualLossless {
			t.Fatal(e, first.Mode)
		}
		makeFrame := func(k byte) *frame.Buffer {
			f := base.Clone()
			for y := roi.Min.Y; y < roi.Max.Y; y++ {
				for x := roi.Min.X; x < roi.Max.X; x++ {
					p := f.Row(y, x, 1)
					p[0] = byte(x) + k
					p[1] = byte(y) + k
					p[2] = k + 70
				}
			}
			f.Pix[0] = k
			return f
		}
		for i, k := range []byte{80, 160} {
			f := makeFrame(k)
			if e = d.Publish(f); e != nil {
				t.Fatal(e)
			}
			u, e := c.NextVisual(ctx)
			if e != nil || u.Mode != VisualRegion || u.Region != roi || u.Video.Size != roi.Size() || u.Reset != (i == 0) {
				t.Fatalf("region %v %v %v", u.Mode, u.Region, e)
			}
			if !bytes.Equal(u.Video.AnnexB, [][]byte{key, delta}[i]) {
				t.Fatal("bad packet")
			}
			for y := 0; y < f.Height; y++ {
				for x := 0; x < f.Width; x++ {
					want := f.Row(y, x, 1)
					if image.Pt(x, y).In(roi) {
						want = base.Row(y, x, 1)
					}
					if !bytes.Equal(u.Frame.Buffer.Row(y, x, 1), want) {
						t.Fatalf("wrong exact background %d,%d", x, y)
					}
				}
			}
			if first.Frame.Buffer.Pix[0] != base.Pix[0] {
				t.Fatal("mutated previous frame")
			}
			if i == 1 {
				rep, e := c.NextVisual(ctx)
				if e != nil || rep.Mode != VisualLossless || !rep.Reset || rep.Sequence() != u.Sequence() || !bytes.Equal(rep.Frame.Buffer.Pix, f.Pix) {
					t.Fatal("exact repair", rep.Mode, e)
				}
			}
		}
		if resets.Load() != 1 || frames.Load() != 2 || closed.Load() != 1 {
			t.Fatal(resets.Load(), frames.Load(), closed.Load())
		}
	})
}
func TestRegionSubtractionAndOldPeer(t *testing.T) {
	roi := image.Rect(4, 4, 16, 16)
	b := image.Rect(0, 0, 20, 20)
	rs, ok := outsideRegion([]image.Rectangle{b}, roi, 256)
	if !ok || visualRectArea(rs) != 400-144 {
		t.Fatal(rs)
	}
	for _, r := range rs {
		if r.Overlaps(roi) {
			t.Fatal(r)
		}
	}
	if _, ok := outsideRegion([]image.Rectangle{b}, roi, 2); ok {
		t.Fatal("limit")
	}
	d, _ := memory.New(solid(t, 320, 180, 0))
	defer d.Close()
	ctx, c := connectHybrid(t, d, ServerConfig{Hybrid: &AdaptiveVideoPolicy{Region: &RegionVideoPolicy{}}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) { return nil, frame.ErrSurfaceUnavailable }})
	if c.Features().Has(FeatureRegionVisual) {
		t.Fatal("unsolicited region capability")
	}
	v, e := c.NextVisual(ctx)
	if e != nil || v.Mode != VisualLossless {
		t.Fatal(e)
	}
}
func TestRegionRejectsCopyAndOverlayDamage(t *testing.T) {
	b := solid(t, 80, 80, 10)
	f := frame.AsPixelFrame(frame.Frame{Buffer: b, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{image.Rect(10, 10, 20, 20)}})
	payload, e := (FrameEncoder{}).Encode(f, 1)
	if e != nil {
		t.Fatal(e)
	}
	if validateRegionDelta(payload, image.Rect(12, 12, 22, 22)) {
		t.Fatal("accepted ROI damage")
	}
	if !validateRegionDelta(payload, image.Rect(30, 30, 40, 40)) {
		t.Fatal("valid outside damage rejected")
	}
	hdr, parts := testWireParts(payload)
	parts[0].mode = frameCopy
	payload = testWireBuild(hdr, parts)
	if validateRegionDelta(payload, image.Rect(30, 30, 40, 40)) {
		t.Fatal("accepted copy from concealed baseline")
	}
}

func TestRegionRepairFlagIsScopedAndComplete(t *testing.T) {
	base := solid(t, 80, 80, 10)
	f := frame.AsPixelFrame(frame.Frame{Buffer: base, Sequence: 1})
	enc := FrameEncoder{}
	full, e := enc.Encode(f, 0)
	if e != nil {
		t.Fatal(e)
	}
	dec := FrameDecoder{}
	if _, e = dec.Apply(full); e != nil {
		t.Fatal(e)
	}
	roi := image.Rect(10, 10, 42, 42)
	next := base.Clone()
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		for x := roi.Min.X; x < roi.Max.X; x++ {
			next.Row(y, x, 1)[0] = 200
		}
	}
	change := frame.AsPixelFrame(frame.Frame{Buffer: next, Sequence: 1, DamageBase: 1, Damage: []image.Rectangle{roi}})
	repair, e := enc.encodeRegionRepair(change, 1)
	if e != nil {
		t.Fatal(e)
	}
	if repair[1] != frameRegionRepairFlag {
		t.Fatal("missing scoped flag")
	}
	if _, e = dec.Apply(repair); e == nil {
		t.Fatal("legacy decoder accepted same-sequence repair")
	}
	if _, e = dec.apply(repair, image.Rect(10, 10, 44, 42)); e == nil {
		t.Fatal("accepted incomplete ROI repair")
	}
	v, e := dec.apply(repair, roi)
	if e != nil || !bytes.Equal(v.Buffer.Pix, next.Pix) {
		t.Fatal(e)
	}
}
func TestRegionCostGuardKeepsCheapExactDesktop(t *testing.T) {
	base := solid(t, 640, 384, 10)
	d, _ := memory.New(base)
	defer d.Close()
	key, delta := testAU(t)
	key = append(key, make([]byte, 100000)...)
	var resets, frames, closed atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	cfg := ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{EnterFraction: .8, EnterFrames: 1, Region: &RegionVideoPolicy{EnterFrames: 1}}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
		return &hybridFixtureEncoder{key: key, delta: delta, reset: &resets, frames: &frames, closed: &closed}, nil
	}}
	done := make(chan error, 1)
	go func() { done <- NewServer(d, cfg).ServeConn(ctx, a) }()
	c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureRegionVisual | FeatureFrames})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { c.Close(); cancel(); <-done }()
	if _, e = c.NextVisual(ctx); e != nil {
		t.Fatal(e)
	}
	src := base.Clone()
	for y := 96; y < 288; y++ {
		for x := 128; x < 448; x++ {
			p := src.Row(y, x, 1)
			p[0] = byte(x)
			p[1] = byte(y)
			p[2] = 101
		}
	}
	if e = d.Publish(src); e != nil {
		t.Fatal(e)
	}
	v, e := c.NextVisual(ctx)
	if e != nil || v.Mode != VisualLossless || !bytes.Equal(v.Frame.Buffer.Pix, src.Pix) || frames.Load() != 1 || closed.Load() != 1 {
		t.Fatal(v.Mode, e, frames.Load(), closed.Load())
	}
}

func TestNativeRegionUsesFullCoherentLease(t *testing.T) {
	key, _ := testAU(t)
	first := solid(t, 640, 384, 10)
	roi := image.Rect(128, 96, 448, 288)
	mem, e := memory.New(first)
	if e != nil {
		t.Fatal(e)
	}
	defer mem.Close()
	d := &pairedFixture{Desktop: mem}
	var calls, factories atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	cfg := ServerConfig{TrustedStream: true, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, IdleRepair: 25 * time.Millisecond, Region: &RegionVideoPolicy{EnterFrames: 1, MinSavings: -1}},
		VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
			t.Error("full encoder selected for ROI")
			return nil, frame.ErrSurfaceUnavailable
		},
		NativeRegionEncoder: func(_ context.Context, size image.Point, region image.Rectangle) (h264.SurfaceEncoder, error) {
			if size != first.Bounds().Size() || region != roi {
				t.Errorf("geometry %v %v", size, region)
			}
			factories.Add(1)
			return pairedFixtureEncoder{key, &calls}, nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- NewServer(d, cfg).ServeConn(ctx, a) }()
	c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureRegionVisual | FeatureFrames})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { c.Close(); cancel(); <-done }()
	if _, e = c.NextVisual(ctx); e != nil {
		t.Fatal(e)
	}
	f := first.Clone()
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		for x := roi.Min.X; x < roi.Max.X; x++ {
			p := f.Row(y, x, 1)
			p[0] = byte(x)
			p[1] = byte(y)
			p[2] = 155
		}
	}
	f.Pix[0] = 88
	if e = mem.Publish(f); e != nil {
		t.Fatal(e)
	}
	v, e := c.NextVisual(ctx)
	if e != nil || v.Mode != VisualRegion || v.Region != roi || calls.Load() != 1 || factories.Load() != 1 || d.separate.Load() != 0 || v.Frame.Buffer.Pix[0] != 88 {
		t.Fatal(v.Mode, v.Region, e, calls.Load(), factories.Load(), d.separate.Load())
	}
	repaired, e := c.NextVisual(ctx)
	if e != nil || repaired.Mode != VisualLossless || repaired.Sequence() != v.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, f.Pix) || d.released.Load() < 3 {
		t.Fatal(repaired.Mode, e, d.released.Load())
	}
}

func TestMixedDesktopProtectsStructuredLargeDamage(t *testing.T) {
	base := solid(t, 640, 384, 10)
	d, _ := memory.New(base)
	defer d.Close()
	var opens atomic.Int32
	cfg := ServerConfig{TrustedStream: true, AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{EnterFrames: 1, Region: &RegionVideoPolicy{EnterFrames: 1}}, CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
		opens.Add(1)
		return nil, frame.ErrSurfaceUnavailable
	}}
	ctx, c := connectHybrid(t, d, cfg)
	defer c.Close()
	first, e := c.NextVisual(ctx)
	if e != nil || first.Mode != VisualLossless {
		t.Fatal(first.Mode, e)
	}
	next := base.Clone()
	for y := 0; y < next.Height; y++ {
		row := next.Row(y, 0, next.Width)
		for x := 0; x < next.Width; x++ {
			v := byte(230)
			if x%11 < 7 && y%19 < 9 {
				v = 20
			}
			row[4*x], row[4*x+1], row[4*x+2] = v, v, v
		}
	}
	if e = d.Publish(next); e != nil {
		t.Fatal(e)
	}
	got, e := c.NextVisual(ctx)
	if e != nil || got.Mode != VisualLossless || !bytes.Equal(got.Frame.Buffer.Pix, next.Pix) || opens.Load() != 0 {
		t.Fatal("large structured change not kept exact", got.Mode, e, opens.Load())
	}
}

func TestContentROINarrowsAndRejectsStructuredOverlay(t *testing.T) {
	b := solid(t, 800, 600, 20)
	group := image.Rect(128, 128, 512, 384)
	photo := image.Rect(128, 128, 384, 384)
	for y := group.Min.Y; y < group.Max.Y; y++ {
		for x := group.Min.X; x < group.Max.X; x++ {
			p := b.Row(y, x, 1)
			if image.Pt(x, y).In(photo) {
				p[0], p[1], p[2] = byte(x*3+y), byte(y*5+x), byte(x+y*7)
			} else {
				v := byte(240)
				if x%13 < 7 && y%17 < 8 {
					v = 12
				}
				p[0], p[1], p[2] = v, v, v
			}
		}
	}
	policy := RegionVideoPolicy{}.normalized()
	candidate := contentROICandidate(b, []image.Rectangle{group}, b.Bounds(), policy)
	if candidate != photo {
		t.Fatalf("video over structured content: %v want %v", candidate, photo)
	}
	if !videoContentEligible(b, photo) || videoContentEligible(b, group) {
		t.Fatal("mixed region guard incorrect")
	}
	// A structured overlay fails the fast-entry content check.
	for y := photo.Min.Y; y < photo.Max.Y; y++ {
		for x := photo.Min.X; x < photo.Min.X+128; x++ {
			p := b.Row(y, x, 1)
			v := byte(240)
			if x%13 < 7 && y%17 < 8 {
				v = 12
			}
			p[0], p[1], p[2] = v, v, v
		}
	}
	if videoContentEligible(b, photo) {
		t.Fatal("overlay passed the fast-entry content check")
	}
}

func TestRegionVideoWithStructuredMotion(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		frames                         int
		wantVideo                      bool
		betweenRequests, waitForMotion time.Duration
	}{
		{"half second stays exact", 3, false, 250 * time.Millisecond, 0},
		{"one second enters video and repairs on idle", 5, true, 250 * time.Millisecond, 0},
		{"slow delivery preserves motion", 4, true, 800 * time.Millisecond, 0},
		{"quiet capture resets motion", 5, false, 0, 600 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := solid(t, 640, 384, 10)
				roi := image.Rect(96, 96, 448, 320)
				key, delta := testAU(t)
				var resets, frames, closed atomic.Int32
				cfg := ServerConfig{Hybrid: &AdaptiveVideoPolicy{Region: &RegionVideoPolicy{MinSavings: -1}},
					CPUVideoEncoder: func(context.Context, image.Point) (h264.Encoder, error) {
						return &hybridFixtureEncoder{key: key, delta: delta, reset: &resets, frames: &frames, closed: &closed}, nil
					}}
				ctx, d, c, _ := connectJPEGTest(t, base, cfg, FeatureFrames|FeatureRegionVisual, nil)
				if err := c.SetPictureCredit(1); err != nil {
					t.Fatal(err)
				}
				nextJPEGTestVisual(t, ctx, c, VisualLossless)
				var f *frame.Buffer
				for i := range tc.frames {
					if i != 0 {
						time.Sleep(tc.betweenRequests)
					}
					// Alternate the edge of the moving region and draw structured glyphs.
					f = base.Clone()
					for y := roi.Min.Y; y < roi.Max.Y; y++ {
						for x := roi.Min.X + 32*(i%2); x < roi.Max.X; x++ {
							v := byte(65 + i*9)
							if (x+i)%13 < 7 && (y+i)%17 < 8 {
								v += 100
							}
							copy(f.Row(y, x, 1), []byte{v, v, v, 255})
						}
					}
					want := VisualLossless
					if tc.wantVideo && i == tc.frames-1 {
						want = VisualRegion
					}
					var u VisualUpdate
					if tc.waitForMotion == 0 {
						u = publishJPEGTestVisual(t, ctx, d, c, f, want)
					} else {
						go func(f *frame.Buffer) {
							time.Sleep(tc.waitForMotion)
							if err := d.Publish(f); err != nil {
								t.Error(err)
							}
						}(f)
						u = nextJPEGTestVisual(t, ctx, c, want)
					}
					if want == VisualRegion && u.Region != roi {
						t.Fatalf("video region %v; want %v", u.Region, roi)
					}
				}
				if !tc.wantVideo {
					return
				}
				time.Sleep(100 * time.Millisecond)
				f = f.Clone()
				for y := 270; y < 286; y++ {
					for x := 200; x < 280; x++ {
						copy(f.Row(y, x, 1), []byte{240, 240, 240, 255})
					}
				}
				u := publishJPEGTestVisual(t, ctx, d, c, f, VisualRegion)
				repair := nextJPEGTestVisual(t, ctx, c, VisualLossless)
				if !repair.Reset || repair.Sequence() != u.Sequence() || !bytes.Equal(repair.Frame.Buffer.Pix, f.Pix) {
					t.Fatal("idle repair did not restore exact pixels")
				}
			})
		})
	}
}
