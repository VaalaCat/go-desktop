package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type fragmentedConn struct{ net.Conn }

func (c fragmentedConn) Write(p []byte) (int, error) {
	if len(p) > 37 {
		p = p[:37]
	}
	return c.Conn.Write(p)
}

type fixture struct {
	*memory.Desktop
	mu           sync.Mutex
	clip         desktop.ClipboardSnapshot
	clipChanged  chan struct{}
	typed        string
	physical     PhysicalKey
	reset        atomic.Int64
	physicalDone chan struct{}
}

func (f *fixture) TypeText(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.typed = text
	return nil
}
func (f *fixture) KeyPhysical(_ context.Context, key desktop.KeyUsage, down bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.physical = PhysicalKey{key, down}
	close(f.physicalDone)
	return nil
}
func (f *fixture) ResetInput(context.Context) error { f.reset.Add(1); return nil }
func (f *fixture) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return desktop.ClipboardSnapshot{Sequence: f.clip.Sequence, Content: f.clip.Content.Clone()}, f.clipChanged, nil
}
func (f *fixture) SetClipboard(_ context.Context, c desktop.ClipboardContent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clip.Sequence++
	f.clip.Content = c.Clone()
	close(f.clipChanged)
	f.clipChanged = make(chan struct{})
	return nil
}
func (f *fixture) CursorSnapshot(context.Context) (desktop.Cursor, <-chan struct{}, error) {
	c := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	c.SetNRGBA(0, 0, color.NRGBA{255, 0, 5, 255})
	return desktop.Cursor{Shape: c, Hotspot: image.Pt(1, 1), Position: image.Pt(2, 3), Visible: true, ShapeID: 7}, nil, nil
}
func (f *fixture) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	p, _, e := f.Snapshot(ctx)
	if e != nil {
		return nil, e
	}
	return []desktop.Display{{ID: "owned", PixelSize: p.Buffer.Bounds().Size()}}, nil
}
func (f *fixture) DisplayModes(context.Context, string) ([]desktop.DisplayMode, error) {
	return []desktop.DisplayMode{{ID: "mode48", PixelSize: image.Pt(48, 24)}}, nil
}
func (f *fixture) SetDisplayMode(_ context.Context, id, mode string) error {
	if id != "owned" || mode != "mode48" {
		return desktop.ErrDisplayModeUnavailable
	}
	b, _ := frame.New(48, 24, 0)
	return f.Publish(b)
}
func (f *fixture) Switch(context.Context, desktop.Spec) error { return nil }
func TestSessionEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, _ := frame.New(32, 24, 0)
	b.Pix[0] = 99
	mem, _ := memory.New(b)
	defer mem.Close()
	f := &fixture{Desktop: mem, clipChanged: make(chan struct{}), physicalDone: make(chan struct{})}
	f.clip.Sequence = 1
	a, z := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- NewServer(f, ServerConfig{TrustedStream: true, AllowInput: true, AllowClipboard: true, AllowDisplayManagement: true, Displays: f}).ServeConn(ctx, fragmentedConn{a})
	}()
	c, e := Connect(ctx, fragmentedConn{z}, ClientConfig{TrustedStream: true, Requested: allFeatures})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if !c.Features().Has(FeatureFrames | FeatureInput | FeaturePhysicalKeys | FeatureTypeText | FeatureClipboard | FeatureCursor | FeatureDisplays | FeatureDisplayManagement) {
		t.Fatal(c.Features())
	}
	first, e := c.NextFrame(ctx)
	if e != nil || !bytes.Equal(first.Buffer.Pix, b.Pix) {
		t.Fatal(e)
	}
	// A waiting incremental request must not block controls on the same stream.
	next := make(chan frame.Frame, 1)
	fault := make(chan error, 1)
	go func() {
		v, e := c.NextFrame(ctx)
		if e != nil {
			fault <- e
		} else {
			next <- v
		}
	}()
	if e = c.TypeText(ctx, "直接中文😀"); e != nil {
		t.Fatal(e)
	}
	if e = c.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	select {
	case <-f.physicalDone:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	f.mu.Lock()
	inputApplied := f.typed == "直接中文😀" && f.physical == (PhysicalKey{desktop.KeyUsageA, true})
	f.mu.Unlock()
	if !inputApplied {
		t.Fatal("native input mismatch")
	}
	if e = c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(3, 4)}); e != nil {
		t.Fatal(e)
	}
	clipIm := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	clipIm.SetNRGBA(1, 0, color.NRGBA{1, 2, 3, 255})
	var p bytes.Buffer
	if e = png.Encode(&p, clipIm); e != nil {
		t.Fatal(e)
	}
	want := desktop.ClipboardContent{Text: "中文📋", PNG: p.Bytes()}
	if e = c.SetClipboard(ctx, want); e != nil {
		t.Fatal(e)
	}
	for {
		select {
		case v := <-c.ClipboardUpdates():
			if v >= 2 {
				goto notify
			}
		case <-ctx.Done():
			t.Fatal("missing clipboard notification")
		}
	}
notify:
	clip, e := c.Clipboard(ctx)
	if e != nil || clip.Content.Text != want.Text || !bytes.Equal(clip.Content.PNG, want.PNG) {
		t.Fatal(clip.Content.Text, e)
	}
	cur, e := c.Cursor(ctx)
	if e != nil || cur.ShapeID != 7 || cur.Shape.NRGBAAt(0, 0).R != 255 || cur.Position != image.Pt(2, 3) {
		t.Fatal(cur, e)
	}
	second := b.Clone()
	second.Pix[0] = 44
	if e = mem.Publish(second); e != nil {
		t.Fatal(e)
	}
	select {
	case v := <-next:
		if v.Buffer.Pix[0] != 44 || first.Buffer.Pix[0] != 99 {
			t.Fatal("stale/mutated frame")
		}
	case e := <-fault:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal("frame stalled")
	}
	ds, e := c.ListDisplays(ctx)
	if e != nil || len(ds) != 1 {
		t.Fatal(ds, e)
	}
	if e = c.SetDisplayMode(ctx, "owned", "not allowed"); e == nil {
		t.Fatal("invalid mode accepted")
	}
	if e = c.SetDisplayMode(ctx, "owned", "mode48"); e != nil {
		t.Fatal(e)
	}
	resized, e := c.NextFrame(ctx)
	if e != nil || resized.Buffer.Width != 48 {
		t.Fatal(resized, e)
	}
	c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server not shut down")
	}
	if f.reset.Load() != 1 {
		t.Fatal("input reset not invoked")
	}
	t.Log("PASS independent native session, actual 37-byte fragmented transport, exact frame/resize, Unicode physical pointer, clipboard PNG+notification, cursor, independent control during static frame wait")
}
func TestSessionDeniedFeatures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	b, _ := frame.New(3, 3, 0)
	m, _ := memory.New(b)
	defer m.Close()
	a, z := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- NewServer(m, ServerConfig{TrustedStream: true}).ServeConn(ctx, a) }()
	c, e := Connect(ctx, z, ClientConfig{TrustedStream: true, Requested: allFeatures})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if c.Features() != FeatureFrames|FeatureFrameGradient|FeatureFrameCopy|FeatureFrameFill|FeatureFrameSparse|FeatureFramePalette|FeatureRankPalette|FeatureFrameAnchor|FeatureTextAtlas|FeatureResidualANS|FeatureTemporalANS|FeatureAnchorSpans|FeatureSparseRuns {
		t.Fatal(c.Features())
	}
	if e = c.TypeText(ctx, "never"); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	if e = c.SetClipboard(ctx, desktop.ClipboardContent{Text: "never"}); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	if e = c.SetDisplayMode(ctx, "x", "y"); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	if _, e = c.NextFrame(ctx); e != nil {
		t.Fatal(e)
	}
	c.Close()
	<-done
}

type nativeFixture struct {
	calls, closed atomic.Int32
	surface       *frame.Surface
}

func (f *nativeFixture) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	f.calls.Add(1)
	return frame.Frame{}, nil, errors.New("CPU snapshot trapped")
}
func (f *nativeFixture) SnapshotSurface(context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	lease, e := f.surface.Retain()
	return frame.SurfaceFrame{Surface: lease, Sequence: 1}, nil, e
}

type auFixture struct{ data []byte }

func (a *auFixture) EncodeSurface(_ context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	if !reset || f.Surface == nil {
		return nil, ErrProtocol
	}
	return a.data, nil
}
func (a *auFixture) Close() error { return nil }
func TestNativeVideoSessionNoCPU(t *testing.T) {
	data, e := os.ReadFile("../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	if e = h264.ValidateStart(data); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	f := &nativeFixture{}
	f.surface, e = frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Size: image.Pt(320, 180), Format: frame.SurfaceNV12}, uintptr(42), nil, func() { f.closed.Add(1) })
	if e != nil {
		t.Fatal(e)
	}
	defer f.surface.Close()
	a, z := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- NewServer(f, ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) { return &auFixture{data}, nil }}).ServeConn(ctx, fragmentedConn{a})
	}()
	c, e := Connect(ctx, fragmentedConn{z}, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureNativeVideo})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	p, e := c.NextVideo(ctx)
	if e != nil || !p.Reset || p.Size != image.Pt(320, 180) || !bytes.Equal(p.AnnexB, data) || f.calls.Load() != 0 || c.Features().Has(FeatureFrames) {
		t.Fatal(p.Size, e, f.calls.Load())
	}
	c.Close()
	<-done
	f.surface.Close()
	if f.closed.Load() != 1 {
		t.Fatal("native lease leaked")
	}
}

var errResizeRefused = errors.New("fixture: resize refused")

type resizeFixture struct {
	*memory.Desktop
	requests chan image.Point
}

func (f *resizeFixture) Resize(_ context.Context, size image.Point) error {
	f.requests <- size
	if size == image.Pt(640, 480) {
		return errResizeRefused
	}
	b, err := frame.New(size.X, size.Y, 0)
	if err != nil {
		return err
	}
	return f.PublishOwned(b)
}

func TestSessionResizeDesktop(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		allowResize, resizer, resize bool
	}{
		{"resizer without permission", false, true, false},
		{"permission without resizer", true, false, false},
		{"authorized resizer", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := frame.New(32, 24, 0)
			if err != nil {
				t.Fatal(err)
			}
			d, err := memory.NewOwned(b)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			var source desktop.Source = d
			resizes := make(chan image.Point, 8)
			if tc.resizer {
				source = &resizeFixture{Desktop: d, requests: resizes}
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			serverConn, clientConn := net.Pipe()
			server := NewServer(source, ServerConfig{TrustedStream: true, AllowResize: tc.allowResize, AllowInput: true})
			done := make(chan error, 1)
			go func() { done <- server.ServeConn(ctx, fragmentedConn{serverConn}) }()
			defer func() {
				clientConn.Close()
				// Closing the peer can interrupt an outstanding frame reply.
				if err := <-done; err != nil && !errors.Is(err, io.ErrClosedPipe) {
					t.Error(err)
				}
			}()
			const maxPixels = 1280 * 720
			client, err := Connect(ctx, fragmentedConn{clientConn}, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureResize | FeatureInput | FeatureDisplays | FeatureDisplayManagement, MaxPixels: maxPixels})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if got := client.Features(); got.Has(FeatureResize) != tc.resize || got&(FeatureDisplays|FeatureDisplayManagement) != 0 {
				t.Fatalf("negotiated features %#x; want resize=%v and no display controls", got, tc.resize)
			}
			before, err := client.NextFrame(ctx)
			if err != nil || before.Buffer.Bounds().Size() != image.Pt(32, 24) {
				t.Fatalf("initial frame: %v", err)
			}

			size := image.Pt(1280, 720)
			err = client.ResizeDesktop(ctx, size)
			if !tc.resize {
				if !errors.Is(err, ErrUnsupported) || len(resizes) != 0 {
					t.Fatalf("unavailable resize: %v, %d backend calls", err, len(resizes))
				}
				// Bypass the local capability check to exercise the server gate.
				if _, err := client.call(ctx, FeatureFrames, resizeDesktop, []byte{5, 0, 2, 208}); !errors.Is(err, ErrUnsupported) || len(resizes) != 0 {
					t.Fatalf("unavailable wire resize: %v, %d backend calls", err, len(resizes))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-resizes:
				if got != size {
					t.Fatalf("backend resize = %v, want %v", got, size)
				}
			default:
				t.Fatal("resize did not reach source")
			}
			after, err := client.NextFrame(ctx)
			if err != nil || after.Buffer.Bounds().Size() != size || after.Sequence <= before.Sequence {
				t.Fatalf("resized frame: sequence %d, %v", after.Sequence, err)
			}

			if err := client.ResizeDesktop(ctx, image.Pt(0, 720)); !errors.Is(err, ErrProtocol) {
				t.Fatalf("zero-width resize = %v, want ErrProtocol", err)
			}
			for _, bad := range []struct {
				name    string
				payload []byte
			}{
				{"short resize", []byte{5, 0, 2}},
				{"zero width", binary.BigEndian.AppendUint16([]byte{0, 0}, 720)},
				{"over peer pixel limit", binary.BigEndian.AppendUint16([]byte{5, 0}, 721)},
			} {
				_, err := client.call(ctx, FeatureResize, resizeDesktop, bad.payload)
				var remote *remoteFailure
				if !errors.As(err, &remote) || remote.Message != ErrProtocol.Error() || len(resizes) != 0 {
					t.Fatalf("%s: %v, %d unexpected backend calls", bad.name, err, len(resizes))
				}
			}

			refusedSize := image.Pt(640, 480)
			var remote *remoteFailure
			if err := client.ResizeDesktop(ctx, refusedSize); !errors.As(err, &remote) || remote.Message != errResizeRefused.Error() {
				t.Fatalf("refused resize = %v, want backend refusal", err)
			}
			ev := desktop.Event{Kind: desktop.Pointer, Position: image.Pt(1, 2)}
			if err := client.Input(ctx, ev); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-d.Events():
				if got != ev {
					t.Fatalf("input = %v, want %v", got, ev)
				}
			case <-ctx.Done():
				t.Fatal("input did not reach source after refusal")
			}
			next := after.Buffer.Clone()
			next.Pix[0] = 42
			if err := d.PublishOwned(next); err != nil {
				t.Fatal(err)
			}
			f, err := client.NextFrame(ctx)
			if err != nil || f.Buffer.Bounds().Size() != size || f.Sequence <= after.Sequence || f.Buffer.Pix[0] != 42 {
				t.Fatalf("frame after refusal: sequence %d, %v", f.Sequence, err)
			}
			retrySize := image.Pt(800, 600)
			if err := client.ResizeDesktop(ctx, retrySize); err != nil {
				t.Fatalf("resize after refusal: %v", err)
			}
			retry, err := client.NextFrame(ctx)
			if err != nil || retry.Buffer.Bounds().Size() != retrySize || retry.Sequence <= f.Sequence {
				t.Fatalf("resized frame after refusal: sequence %d, %v", retry.Sequence, err)
			}
		})
	}
}

func TestPictureControlCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name           string
		pacing, raster bool
		disablePacing  bool
		wantLatency    bool
	}{
		{"pacing and raster", true, true, false, true},
		{"pacing alone", true, false, false, false},
		{"raster default pacing", false, true, false, true},
		{"raster unpaced", false, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			// Pass an RFB source directly to Session without a viewport.
			src := rfb.NewSource(nil)
			cfg := ServerConfig{TrustedStream: true, AllowJPEG: tc.raster, Hybrid: &AdaptiveVideoPolicy{}, DisablePacing: tc.disablePacing}
			if tc.pacing {
				cfg.Pacing = &PacingPolicy{}
			}
			a, b := net.Pipe()
			done := make(chan error, 1)
			go func() { done <- NewServer(src, cfg).ServeConn(ctx, a) }()
			defer func() { b.Close(); <-done }()
			c, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureHybridVisual | FeatureVisualRaster | FeatureOutputSize | FeaturePictureLatency})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if c.Features().Has(FeatureOutputSize) || c.Features().Has(FeaturePictureLatency) != tc.wantLatency {
				t.Fatalf("features=%#x", c.Features())
			}
			if err := c.SetOutputSize(ctx, 50, image.Point{}); !errors.Is(err, ErrUnsupported) {
				t.Fatal(err)
			}
		})
	}
}

type startupCursorSource struct {
	*fixture
	firstFrame  <-chan struct{}
	cursorReady <-chan struct{}
}

func (s startupCursorSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	select {
	case <-s.firstFrame:
		return s.fixture.Snapshot(ctx)
	case <-ctx.Done():
		return frame.Frame{}, nil, ctx.Err()
	}
}

func (s startupCursorSource) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	select {
	case <-s.cursorReady:
		return s.fixture.CursorSnapshot(ctx)
	default:
		return desktop.Cursor{}, s.cursorReady, desktop.ErrCursorUnavailable
	}
}

type startupCursorProvider struct{ source desktop.Desktop }

func (p startupCursorProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return p.source, nil
}
func (startupCursorProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Cursor: true}, nil
}
func (startupCursorProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return nil, nil
}

func TestCursorWatchBeforeFirstFrame(t *testing.T) {
	for _, tc := range []struct {
		name      string
		viewport  bool
		scaled    bool
		permanent bool
		position  image.Point
	}{
		{name: "temporary unavailability", position: image.Pt(2, 3)},
		{name: "permanent unavailability", permanent: true},
		{name: "fixed viewport", viewport: true, position: image.Pt(1, 3)},
		{name: "scaled viewport", viewport: true, scaled: true, position: image.Pt(1, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				pixels, err := frame.New(16, 8, 0)
				if err != nil {
					t.Fatal(err)
				}
				mem, err := memory.NewOwned(pixels)
				if err != nil {
					t.Fatal(err)
				}
				defer mem.Close()
				firstFrame := make(chan struct{})
				var cursorReady chan struct{}
				if !tc.permanent {
					cursorReady = make(chan struct{})
					if tc.viewport {
						close(cursorReady)
					}
				}
				source := startupCursorSource{&fixture{Desktop: mem}, firstFrame, cursorReady}
				var view desktop.Desktop = source
				wantSize, shapeSize := image.Pt(16, 8), image.Pt(2, 2)
				if tc.viewport {
					capture, err := engine.Open(ctx, startupCursorProvider{source}, desktop.Spec{})
					if err != nil {
						t.Fatal(err)
					}
					defer capture.Close()
					shapeSize = image.Pt(1, 1)
					if tc.scaled {
						view = capture.AttachScaledViewport(false)
						wantSize = image.Pt(8, 4)
						if err := view.(desktop.OutputSizer).SetOutputSize(ctx, 50, image.Point{}); err != nil {
							t.Fatal(err)
						}
					} else {
						wantSize = image.Pt(8, 8)
						view, err = capture.AttachViewport(false, wantSize)
						if err != nil {
							t.Fatal(err)
						}
					}
					defer view.Close()
				}
				srv := NewServer(view, ServerConfig{TrustedStream: true})
				if tc.permanent {
					// Check the watcher itself exits, rather than waiting on a nil channel.
					stopped := make(chan struct{})
					go func() { srv.watchCursor(ctx, nil, cancel); close(stopped) }()
					synctest.Wait()
					select {
					case <-stopped:
					default:
						t.Fatal("watcher did not exit for a permanent error")
					}
				}
				a, b := net.Pipe()
				done := make(chan error, 1)
				go func() { done <- srv.ServeConn(ctx, a) }()
				defer func() { b.Close(); <-done }()
				client, err := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureCursor})
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				synctest.Wait()
				if _, err := client.Cursor(ctx); !errors.Is(err, desktop.ErrCursorUnavailable) {
					t.Fatalf("before first frame: %v", err)
				}
				select {
				case <-client.CursorUpdates():
					t.Fatal("notified while cursor unavailable")
				default:
				}
				close(firstFrame)
				first, err := client.NextFrame(ctx)
				if err != nil || first.Buffer.Bounds().Size() != wantSize {
					t.Fatalf("first frame: %v", err)
				}
				if tc.permanent {
					if _, err := client.Cursor(ctx); !errors.Is(err, desktop.ErrCursorUnavailable) {
						t.Fatal(err)
					}
					return
				}
				if !tc.viewport {
					close(cursorReady)
				}
				select {
				case <-client.CursorUpdates():
				case <-ctx.Done():
					t.Fatal("no cursor notification after first frame")
				}
				got, err := client.Cursor(ctx)
				if err != nil || !got.Visible || got.Position != tc.position || got.Shape == nil || got.Shape.Bounds().Size() != shapeSize || got.Shape.NRGBAAt(0, 0).R != 255 {
					t.Fatalf("cursor = %+v, err = %v", got, err)
				}
			})
		})
	}
}
