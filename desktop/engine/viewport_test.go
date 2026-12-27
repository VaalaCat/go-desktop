package engine

import (
	"bytes"
	"context"
	"errors"
	"image"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

func TestViewportSharedCaptureAndControl(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p := &provider{}
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	src, _ := frame.New(3840, 2160, 0)
	for i := 0; i < len(src.Pix); i += 4 {
		src.Pix[i], src.Pix[i+3] = 42, 255
	}
	if e = p.last.PublishOwned(src); e != nil {
		t.Fatal(e)
	}
	v, e := s.AttachViewport(true, image.Pt(320, 240))
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	other, e := s.AttachViewport(false, image.Pt(640, 360))
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	original := s.Attach(false)
	defer original.Close()
	a, ch, e := desktop.ReadPixels(ctx, v)
	if e != nil {
		t.Fatal(e)
	}
	b, _, e := desktop.ReadPixels(ctx, original)
	if e != nil || b.Buffer != src {
		t.Fatal("original changed", e)
	}
	c, _, e := desktop.ReadPixels(ctx, other)
	if e != nil || c.Buffer.Bounds().Size() != image.Pt(640, 360) || p.opens != 1 {
		t.Fatal("separate source", e)
	}
	if _, ok := other.(desktop.InputSink); ok {
		t.Fatal("readonly input")
	}
	if _, ok := v.(frame.SurfaceSource); ok {
		t.Fatal("unscaled GPU surface exposed")
	}
	if _, ok := v.(desktop.Resizer); ok {
		t.Fatal("fixed viewport modifies host")
	}
	same, err := s.AttachViewport(false, image.Pt(320, 240))
	if err != nil {
		t.Fatal(err)
	}
	defer same.Close()
	sameFrame, _, err := desktop.ReadPixels(ctx, same)
	if err != nil || sameFrame.Buffer != a.Buffer {
		t.Fatal("same capture and viewport rendered twice", err)
	}
	a2, ch2, e := desktop.ReadPixels(ctx, v)
	if e != nil || a2.Buffer != a.Buffer || ch != ch2 || a2.Sequence != a.Sequence {
		t.Fatal("idle scaling or identity changed", e)
	}
	sink := v.(desktop.InputSink)
	if e = sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120), Buttons: 1}); e != nil {
		t.Fatal(e)
	}
	if ev := <-p.last.Events(); ev.Position != image.Pt(1926, 1086) || ev.Buttons != 1 {
		t.Fatal(ev)
	}
	if e = sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 0), Buttons: 0}); e != nil {
		t.Fatal(e)
	}
	if ev := <-p.last.Events(); ev.Position.Y != 6 || ev.Buttons != 0 {
		t.Fatal(ev)
	}
	if e = sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 0), Buttons: 1}); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	select {
	case ev := <-p.last.Events():
		t.Fatal("letterbox clicked", ev)
	default:
	}
	next := src.Clone()
	for y := 1000; y < 1200; y++ {
		row := next.Row(y, 1000, 200)
		for i := 0; i < len(row); i += 4 {
			row[i] = 123
		}
	}
	if e = p.last.PublishOwned(next); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	u, _, e := desktop.ReadPixels(ctx, v)
	if e != nil || u.Sequence != a.Sequence+1 || len(u.Damage) != 1 || u.DamageBase != a.Sequence || u.Generation != a.Generation {
		t.Fatal(u, e)
	}
	if !u.Damage[0].In(image.Rect(0, 30, 320, 210)) || u.Damage[0].Dx() >= 320 {
		t.Fatal(u.Damage)
	}
	// Replaced geometry cannot be used with the old mapping.
	if e = s.Switch(ctx, desktop.Spec{}); e != nil {
		t.Fatal(e)
	}
	if e = sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120)}); !errors.Is(e, desktop.ErrStaleInputGeometry) {
		t.Fatal(e)
	}
	f, _, e := desktop.ReadPixels(ctx, v)
	if e != nil || f.Generation <= u.Generation || f.DamageBase != 0 || f.Buffer.Bounds().Size() != a.Buffer.Bounds().Size() {
		t.Fatal(f, e)
	}
}

type viewportCursorFixture struct {
	*memory.Desktop
	cursor desktop.Cursor
}

func (d *viewportCursorFixture) CursorSnapshot(context.Context) (desktop.Cursor, <-chan struct{}, error) {
	return d.cursor, nil, nil
}

func TestViewportCursor(t *testing.T) {
	ctx := context.Background()
	b, _ := frame.New(640, 360, 0)
	d, _ := memory.NewOwned(b)
	shape := image.NewNRGBA(image.Rect(0, 0, 20, 20))
	cur := &viewportCursorFixture{Desktop: d, cursor: desktop.Cursor{Shape: shape, Position: image.Pt(320, 180), Hotspot: image.Pt(10, 10), Visible: true, ShapeID: 7}}
	s := newSession(&provider{}, cur, desktop.Spec{}, "")
	defer s.Close()
	v, e := s.AttachViewport(false, image.Pt(320, 240))
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	_, _, e = v.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	cs := v.(desktop.CursorSource)
	c, _, e := cs.CursorSnapshot(ctx)
	if e != nil || c.Position != image.Pt(160, 120) || c.Shape.Bounds().Size() != image.Pt(10, 10) || c.Hotspot != image.Pt(5, 5) || !c.Visible {
		t.Fatal(c, e)
	}
	cur.cursor.Position = image.Pt(10, 10)
	n, _, e := cs.CursorSnapshot(ctx)
	if e != nil || n.Shape != c.Shape || n.ShapeID != c.ShapeID || n.Position != image.Pt(5, 35) {
		t.Fatal(n, e)
	}
}

func TestScaledViewportSharesOnlyIdenticalMapping(t *testing.T) {
	ctx := t.Context()
	p := &provider{}
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	for _, tc := range []struct {
		name        string
		w, h, scale int
		out         image.Point
	}{
		{"portrait", 14, 10, 75, image.Pt(10, 6)},
		{"landscape", 10, 14, 75, image.Pt(6, 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, _ := frame.New(tc.w, tc.h, 0)
			for i := 0; i < len(src.Pix); i += 4 {
				copy(src.Pix[i:], []byte{31, 83, 147, 255})
			}
			if e := p.last.PublishOwned(src); e != nil {
				t.Fatal(e)
			}
			fixed, e := s.AttachViewport(false, tc.out)
			if e != nil {
				t.Fatal(e)
			}
			defer fixed.Close()
			scaled := s.AttachScaledViewport(true)
			if e := scaled.(desktop.OutputSizer).SetOutputSize(ctx, tc.scale, image.Point{}); e != nil {
				t.Fatal(e)
			}
			defer scaled.Close()
			a, _, e := desktop.ReadPixels(ctx, fixed)
			if e != nil {
				t.Fatal(e)
			}
			b, _, e := desktop.ReadPixels(ctx, scaled)
			if e != nil {
				t.Fatal(e)
			}
			if a.Buffer == b.Buffer || [4]byte(b.Buffer.Row(0, 0, 1)) != [4]byte{31, 83, 147, 255} {
				t.Fatal("fixed and scaled mapping shared black padding")
			}
			if _, ok := scaled.(desktop.Resizer); !ok {
				t.Fatal("scaled controller does not support resize")
			}
		})
	}
}

var viewportColor = []byte{78, 49, 123, 255}

type scalableDesktop struct{ *memory.Desktop }

func (*scalableDesktop) pixels(size image.Point) *frame.Buffer {
	b, _ := frame.New(size.X, size.Y, 0)
	for i := 0; i < len(b.Pix); i += 4 {
		copy(b.Pix[i:], viewportColor)
	}
	return b
}
func (d *scalableDesktop) Resize(_ context.Context, size image.Point) error {
	return d.PublishOwned(d.pixels(size))
}

type scalableProvider struct{ current *scalableDesktop }

func (*scalableProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, Resize: true}, nil
}
func (p *scalableProvider) Open(_ context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	size := image.Pt(1920, 1080)
	if spec.DisplayID == "two" {
		size = image.Pt(1024, 768)
	}
	d := &scalableDesktop{}
	d.Desktop, _ = memory.NewOwned(d.pixels(size))
	p.current = d
	return d, nil
}
func (p *scalableProvider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	f, _, e := p.current.Snapshot(ctx)
	return []desktop.Display{{ID: "one", PixelSize: f.Buffer.Bounds().Size()}, {ID: "two", PixelSize: image.Pt(1024, 768)}}, e
}
func (*scalableProvider) DisplayModes(context.Context, string) ([]desktop.DisplayMode, error) {
	return []desktop.DisplayMode{{ID: "720", PixelSize: image.Pt(1280, 720)}}, nil
}
func (p *scalableProvider) SetDisplayMode(ctx context.Context, id, mode string) error {
	if id != "one" || mode != "720" {
		return desktop.ErrDisplayModeUnavailable
	}
	return p.current.Resize(ctx, image.Pt(1280, 720))
}

func TestScaledViewportSessionControl(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		check := func(e error) {
			t.Helper()
			if e != nil {
				t.Fatal(e)
			}
		}
		p := &scalableProvider{}
		s, e := Open(ctx, p, desktop.Spec{DisplayID: "one"})
		check(e)
		defer s.Close()
		d := s.AttachScaledViewport(true)
		defer d.Close()
		// Original pixels pass through without creating a scaled buffer.
		raw, _, e := p.current.Snapshot(ctx)
		check(e)
		initial, _, e := desktop.ReadPixels(ctx, d)
		check(e)
		if initial.Buffer != raw.Buffer {
			t.Fatal("unscaled attachment copied pixels")
		}
		a, b := net.Pipe()
		done := make(chan error, 1)
		cfg := session.ServerConfig{TrustedStream: true, AllowInput: true, AllowResize: true, AllowDisplayManagement: true, Displays: s}
		go func() { done <- session.NewServer(d, cfg).ServeConn(ctx, a) }()
		wantFeatures := session.FeatureFrames | session.FeatureInput | session.FeatureResize | session.FeatureDisplays | session.FeatureDisplayManagement | session.FeatureOutputSize
		c, e := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: wantFeatures})
		check(e)
		defer func() { c.Close(); <-done }()
		if !c.Features().Has(wantFeatures) {
			t.Fatalf("features %#x", c.Features())
		}
		read := func(want image.Point, waitForFinalSize bool) {
			t.Helper()
			for {
				u, err := c.NextVisual(ctx)
				if err != nil {
					t.Fatalf("read complete %v: %v", want, err)
				}
				size := u.Size()
				if u.Mode != session.VisualLossless || !u.Reset || u.Frame.Buffer == nil || !bytes.Equal(u.Frame.Buffer.Row(size.Y-1, size.X-1, 1), viewportColor) {
					t.Fatalf("want complete %v, got %v mode %v reset=%t", want, size, u.Mode, u.Reset)
				}
				if size == want {
					return
				}
				if !waitForFinalSize {
					t.Fatalf("want size %v, got %v", want, size)
				}
				// 已预取的可靠帧可包含中间尺寸，按顺序读到最后一次缩放。
			}
		}
		read(image.Pt(1920, 1080), false)
		attempt := func(position image.Point, buttons uint8, frameSize, want image.Point) {
			t.Helper()
			check(c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: position, Buttons: buttons, FrameSize: frameSize}))
			select {
			case e := <-p.current.Events():
				if e.Position != want || e.Buttons != buttons {
					t.Fatalf("pointer: %v, want %v buttons %d", e, want, buttons)
				}
			case err := <-c.InputErrors():
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		original := image.Pt(1920, 1080)
		attempt(image.Pt(400, 300), 1, original, image.Pt(400, 300))
		check(c.SetOutputSize(ctx, 50, image.Point{}))
		attempt(image.Pt(420, 320), 1, original, image.Pt(420, 320))
		read(image.Pt(960, 540), false)
		attempt(image.Pt(430, 330), 1, original, image.Pt(430, 330))
		attempt(image.Pt(-1, -1), 0, original, image.Pt(430, 330))
		attempt(image.Pt(400, 300), 1, original, image.Pt(400, 300))
		attempt(image.Pt(400, 300), 0, original, image.Pt(400, 300))
		check(c.SetOutputSize(ctx, 100, image.Point{}))
		read(image.Pt(1920, 1080), false)

		pending := make(chan session.VisualUpdate, 1)
		pendingErr := make(chan error, 1)
		go func() { f, e := c.NextVisual(ctx); pending <- f; pendingErr <- e }()
		synctest.Wait()
		check(c.SetOutputSize(ctx, 50, image.Point{}))
		got := <-pending
		check(<-pendingErr)
		if got.Size() != image.Pt(960, 540) || !got.Reset {
			t.Fatalf("pending request returned %v (reset=%t)", got.Size(), got.Reset)
		}
		for _, step := range []struct {
			name   string
			op     func() error
			output image.Point
		}{
			{"fit window", func() error { return c.SetOutputSize(ctx, 100, image.Pt(800, 600)) }, image.Pt(800, 450)},
			{"remote mode", func() error {
				ds, e := c.ListDisplays(ctx)
				check(e)
				if ds[0].PixelSize != image.Pt(1920, 1080) {
					t.Fatal(ds)
				}
				m, e := c.DisplayModes(ctx, "one")
				check(e)
				if m[0].PixelSize != image.Pt(1280, 720) {
					t.Fatal(m)
				}
				return c.SetDisplayMode(ctx, "one", "720")
			}, image.Pt(800, 450)},
			{"remote resize", func() error { return c.ResizeDesktop(ctx, image.Pt(1000, 800)) }, image.Pt(750, 600)},
			{"switch", func() error { return c.SwitchDisplay(ctx, "two") }, image.Pt(800, 600)},
			{"rapid updates", func() error {
				for i := range 10 {
					if e := c.SetOutputSize(ctx, 41+i, image.Point{}); e != nil {
						return e
					}
				}
				return nil
			}, image.Pt(512, 384)},
			{"original", func() error { return c.SetOutputSize(ctx, 100, image.Point{}) }, image.Pt(1024, 768)},
		} {
			t.Log(step.name)
			check(step.op())
			read(step.output, step.name == "rapid updates")
			switch step.name {
			case "remote resize":
				attempt(image.Pt(400, 200), 1, image.Pt(800, 450), image.Pt(500, 356))
				attempt(image.Pt(-1, -1), 0, image.Pt(800, 450), image.Pt(500, 356))
			case "rapid updates":
				attempt(image.Pt(20, 30), 1, image.Point{}, image.Pt(41, 61))
				attempt(image.Pt(20, 30), 0, image.Point{}, image.Pt(41, 61))
			}
		}
	})
}

// Delay transport responses without blocking upstream input, as on a WAN.
type viewportDelayedConn struct{ net.Conn }

func (c viewportDelayedConn) Write(p []byte) (int, error) {
	time.Sleep(300 * time.Millisecond)
	return c.Conn.Write(p)
}

func TestScaledViewportClickBeforeWANFrameArrives(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p := &scalableProvider{}
	eng, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	view := eng.AttachScaledViewport(true)
	defer view.Close()
	a, b := net.Pipe()
	pa, pb := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- session.NewServer(view, session.ServerConfig{TrustedStream: true, AllowInput: true}).ServeLanes(ctx, session.Lanes{Control: a, Picture: viewportDelayedConn{pa}})
	}()
	defer func() { b.Close(); pb.Close(); <-done }()
	c, err := session.ConnectLanes(ctx, session.Lanes{Control: b, Picture: pb}, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames | session.FeatureInput | session.FeatureOutputSize})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	old, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.SetOutputSize(ctx, 50, image.Point{}); err != nil {
		t.Fatal(err)
	}
	newFrame := make(chan image.Point, 1)
	go func() {
		f, e := c.NextFrame(ctx)
		if e != nil {
			newFrame <- image.Point{}
			return
		}
		newFrame <- f.Buffer.Bounds().Size()
	}()
	time.Sleep(100 * time.Millisecond)
	if err = c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(400, 300), Buttons: 1, FrameSize: old.Buffer.Bounds().Size()}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-p.current.Events():
		if e.Position != image.Pt(400, 300) || e.Buttons != 1 {
			t.Fatal(e)
		}
	case <-newFrame:
		t.Fatal("click arrived after updated picture")
	case err := <-c.InputErrors():
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if size := <-newFrame; size != image.Pt(960, 540) {
		t.Fatal(size)
	}
}

func TestViewportCursorWaitsForFirstFrame(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scaled bool
		want   image.Point
	}{
		{name: "fixed", want: image.Pt(160, 120)},
		{name: "scaled", scaled: true, want: image.Pt(160, 90)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pixels, err := frame.New(640, 360, 0)
			if err != nil {
				t.Fatal(err)
			}
			mem, err := memory.NewOwned(pixels)
			if err != nil {
				t.Fatal(err)
			}
			cur := desktop.Cursor{Position: image.Pt(320, 180), Visible: true, ShapeID: 7, Shape: image.NewNRGBA(image.Rect(0, 0, 20, 20))}
			s := newSession(&provider{}, &viewportCursorFixture{Desktop: mem, cursor: cur}, desktop.Spec{}, "")
			defer s.Close()
			var view desktop.Desktop
			if tc.scaled {
				view = s.AttachScaledViewport(false)
				err = view.(desktop.OutputSizer).SetOutputSize(ctx, 50, image.Point{})
			} else {
				view, err = s.AttachViewport(false, image.Pt(320, 240))
			}
			if err != nil {
				t.Fatal(err)
			}
			defer view.Close()
			cursor := view.(desktop.CursorSource)
			_, changed, err := cursor.CursorSnapshot(ctx)
			if !errors.Is(err, desktop.ErrCursorUnavailable) || changed == nil {
				t.Fatalf("cursor before first frame: channel=%v, err=%v", changed, err)
			}
			select {
			case <-changed:
				t.Fatal("cursor woke before the first frame")
			default:
			}
			if _, _, err := desktop.ReadPixels(ctx, view); err != nil {
				t.Fatal(err)
			}
			select {
			case <-changed:
			default:
				t.Fatal("first frame did not wake cursor waiters")
			}
			got, _, err := cursor.CursorSnapshot(ctx)
			if err != nil || !got.Visible || got.Position != tc.want || got.Shape == nil || got.Shape.Bounds().Size() != image.Pt(10, 10) {
				t.Fatalf("cursor after first frame: %+v, err=%v", got, err)
			}
		})
	}
}

func TestViewportSessionColorDepth(t *testing.T) {
	for _, tc := range []struct {
		name    string
		percent int
	}{{"identity", 100}, {"scaled", 50}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			p := &provider{}
			engine, err := Open(ctx, p, desktop.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			src, _ := frame.New(8, 6, 0)
			for i := 0; i < len(src.Pix); i += 4 {
				src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = byte(i), 128, 237, 255
			}
			if err = p.last.PublishOwned(src); err != nil {
				t.Fatal(err)
			}
			view, other := engine.AttachScaledViewport(true), engine.AttachScaledViewport(false)
			defer view.Close()
			defer other.Close()
			if err = other.(desktop.OutputSizer).SetOutputSize(ctx, tc.percent, image.Point{}); err != nil {
				t.Fatal(err)
			}
			a, b := net.Pipe()
			done := make(chan error, 1)
			go func() { done <- session.NewServer(view, session.ServerConfig{TrustedStream: true}).ServeConn(ctx, a) }()
			peer, err := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames | session.FeatureColorDepth | session.FeatureOutputSize})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { peer.Close(); <-done }()
			if !peer.Features().Has(session.FeatureColorDepth) {
				t.Fatal("color depth not negotiated")
			}
			if err = peer.SetOutputSize(ctx, tc.percent, image.Point{}); err != nil {
				t.Fatal(err)
			}
			original, err := peer.NextFrame(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantOriginal := bytes.Clone(original.Buffer.Pix)
			if err = peer.SetColorDepth(ctx, 12); !errors.Is(err, session.ErrProtocol) {
				t.Fatalf("invalid depth: %v", err)
			}
			for _, depth := range []frame.ColorDepth{16, 8, 4, 32} {
				if err = peer.SetColorDepth(ctx, depth); err != nil {
					t.Fatal(err)
				}
				update, err := peer.NextFrame(ctx)
				if err != nil {
					t.Fatal(err)
				}
				want, err := depth.ReduceColors(original.Buffer)
				if err != nil {
					t.Fatal(err)
				}
				if update.DamageBase != 0 || update.Buffer.Bounds() != original.Buffer.Bounds() || !bytes.Equal(update.Buffer.Pix, (frame.PixelFrame{Buffer: want}).Materialize().Buffer.Pix) {
					t.Fatalf("depth %d did not replace the whole frame", depth)
				}
				untouched, _, err := desktop.ReadPixels(ctx, other)
				if err != nil || !bytes.Equal(untouched.Materialize().Buffer.Pix, wantOriginal) {
					t.Fatalf("depth %d affected the other viewport: %v", depth, err)
				}
			}
		})
	}
}
