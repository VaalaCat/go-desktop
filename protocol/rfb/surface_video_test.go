package rfb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

// A native-handle fixture that deliberately has no CPU snapshot. Real
// Annex-B packets are used on the wire; the test surface encoder/decoder
// handles are simulated, not a claim about Linux hardware codecs.
type surfaceFixtureSource struct {
	store    frame.SurfaceStore
	cpu      atomic.Int32
	released atomic.Int32
}

func (s *surfaceFixtureSource) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	s.cpu.Add(1)
	return frame.Frame{}, nil, errors.New("test: unexpected CPU snapshot")
}
func (s *surfaceFixtureSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return s.store.SnapshotSurface(ctx)
}
func (s *surfaceFixtureSource) publish(t *testing.T, size image.Point, id uint64, releaseSignal chan struct{}) {
	t.Helper()
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: size}, id, nil, func() {
		s.released.Add(1)
		if releaseSignal != nil {
			close(releaseSignal)
		}
	})
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.Publish(frame.SurfaceFrame{Surface: lease, Sequence: id, Time: time.Now()}); e != nil {
		lease.Close()
		t.Fatal(e)
	}
	lease.Close()
}
func packetsFixture(t *testing.T) [][]byte {
	t.Helper()
	data, e := os.ReadFile("../rtsp/testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	packets := splitAUD(data)
	if len(packets) != 2 {
		t.Fatalf("expected real two-frame fixture, got %d", len(packets))
	}
	if e = h264.ValidateStart(packets[0]); e != nil {
		t.Fatal(e)
	}
	if h264.ValidateStart(packets[1]) == nil {
		t.Fatal("expected dependent frame")
	}
	return packets
}

type surfaceFixtureEncoder struct {
	packets               [][]byte
	encoded               chan uint64
	calls, resets, closes *atomic.Int32
	failSecond            bool
}

func (e *surfaceFixtureEncoder) EncodeSurface(ctx context.Context, f frame.SurfaceFrame, reset bool) ([]byte, error) {
	if err := f.Surface.Use(ctx, func(_ frame.SurfaceDesc, h any) error {
		if h != f.Sequence {
			return fmt.Errorf("test: wrong capture handle %v vs %d", h, f.Sequence)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	n := e.calls.Add(1)
	if e.failSecond && n > 1 {
		return nil, errors.New("test: native device lost")
	}
	if e.encoded != nil {
		e.encoded <- f.Sequence
	}
	if reset {
		e.resets.Add(1)
		return e.packets[0], nil
	}
	return e.packets[1], nil
}
func (e *surfaceFixtureEncoder) Close() error { e.closes.Add(1); return nil }

type surfaceFixtureDecoder struct {
	packets  [][]byte
	size     image.Point
	closed   *atomic.Int32
	released *atomic.Int32
	decoded  int
	badSize  bool
}

func (d *surfaceFixtureDecoder) DecodeSurface(_ context.Context, data []byte) (frame.SurfaceFrame, error) {
	expect := d.packets[0]
	if d.decoded > 0 {
		expect = d.packets[1]
	}
	if !bytes.Equal(expect, data) {
		return frame.SurfaceFrame{}, errors.New("test: real Annex-B payload changed")
	}
	d.decoded++
	size := d.size
	if d.badSize {
		size.X -= 2
	}
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceWebVideoFrame, Format: frame.SurfaceOpaque, Size: size}, bytes.Clone(data), nil, func() { d.released.Add(1) })
	return frame.SurfaceFrame{Surface: lease, Sequence: uint64(d.decoded)}, e
}
func (d *surfaceFixtureDecoder) Close() error { d.closed.Add(1); return nil }

type surfaceFixtureRun struct {
	c                                                            *Client
	src                                                          *surfaceFixtureSource
	stream                                                       *readCounter
	serverDone                                                   chan error
	calls, resets, encoderCloses, decoderCloses, decoderReleased atomic.Int32
	packets                                                      [][]byte
}

func connectSurfaceFixture(t *testing.T, src *surfaceFixtureSource, encoded chan uint64, failSecond bool, client func(*surfaceFixtureRun) ClientConfig) *surfaceFixtureRun {
	t.Helper()
	r := &surfaceFixtureRun{src: src, serverDone: make(chan error, 1), packets: packetsFixture(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	left, right := net.Pipe()
	s := NewServer(src, ServerConfig{AllowNone: true, H264SurfaceEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
		return &surfaceFixtureEncoder{packets: r.packets, encoded: encoded, calls: &r.calls, resets: &r.resets, closes: &r.encoderCloses, failSecond: failSecond}, nil
	}})
	go func() { r.serverDone <- s.ServeConn(ctx, left) }()
	t.Cleanup(func() { cancel(); _ = right.Close(); _ = left.Close(); _ = src.store.Close() })
	r.stream = &readCounter{ReadWriteCloser: right}
	var e error
	r.c, e = Connect(ctx, r.stream, client(r))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = r.c.Close() })
	return r
}
func nativeFixtureClient(r *surfaceFixtureRun) ClientConfig {
	return ClientConfig{AllowNone: true, H264SurfaceDecoder: func(_ context.Context, size image.Point) (h264.SurfaceDecoder, error) {
		return &surfaceFixtureDecoder{packets: r.packets, size: size, closed: &r.decoderCloses, released: &r.decoderReleased}, nil
	}}
}
func (t *surfaceFixtureRun) request(tst *testing.T, r image.Rectangle, inc bool) SurfaceUpdate {
	tst.Helper()
	if e := t.c.Request(r, inc); e != nil {
		tst.Fatal(e)
	}
	u, e := t.c.ReadSurfaceUpdate()
	if e != nil {
		tst.Fatal(e)
	}
	return u
}
func (t *surfaceFixtureRun) waitServer(tst *testing.T) error {
	tst.Helper()
	select {
	case e := <-t.serverDone:
		return e
	case <-time.After(time.Second):
		tst.Fatal("server did not stop")
		return nil
	}
}
func TestNativeRFBAnnexBLeaseResetAndNoCPUFramebuffer(t *testing.T) {
	src := &surfaceFixtureSource{}
	size := image.Pt(320, 180)
	bounds := image.Rectangle{Max: size}
	src.publish(t, size, 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, nativeFixtureClient)
	if r.c.buffer != nil {
		t.Fatal("native client allocated CPU framebuffer")
	}
	if _, e := r.c.ReadUpdate(); !errors.Is(e, ErrNativeVideoRequired) {
		t.Fatalf("wrong API cannot consume native mode: %v", e)
	}
	n := r.stream.bytes.Load()
	u1 := r.request(t, bounds, false)
	if u1.Frame.Surface == nil || u1.Frame.Sequence != 1 || u1.Bounds != bounds {
		t.Fatalf("unexpected first native update: %+v", u1)
	}
	if r.stream.bytes.Load()-n != int64(len(r.packets[0])+24) {
		t.Fatal("not actual full-frame ID50/reset payload")
	}
	app, e := u1.Frame.Surface.Retain()
	if e != nil {
		t.Fatal(e)
	}
	defer app.Close()
	u1.Close()
	src.publish(t, size, 2, nil)
	n = r.stream.bytes.Load()
	u2 := r.request(t, bounds, true)
	if u2.Frame.Sequence != 2 || r.stream.bytes.Load()-n != int64(len(r.packets[1])+24) {
		t.Fatal("dependent ID50 not delivered")
	}
	u2.Close()
	// A nonincremental request demands an actual reset/keyframe even if
	// the native source has not changed. Old renderer leases remain valid.
	n = r.stream.bytes.Load()
	u3 := r.request(t, bounds, false)
	if u3.Frame.Sequence != 3 || r.stream.bytes.Load()-n != int64(len(r.packets[0])+24) {
		t.Fatal("forced reset missing")
	}
	u3.Close()
	if r.resets.Load() != 2 || r.decoderCloses.Load() != 1 || r.calls.Load() != 3 {
		t.Fatalf("unexpected reset lifecycle %d %d %d", r.resets.Load(), r.decoderCloses.Load(), r.calls.Load())
	}
	r.c.Close()
	_ = r.waitServer(t)
	if src.cpu.Load() != 0 {
		t.Fatal("native source CPU readback attempted")
	}
	if r.decoderCloses.Load() != 2 || r.decoderReleased.Load() != 2 || r.encoderCloses.Load() != 1 {
		t.Fatalf("incorrect codec/lease release counts %d %d %d", r.decoderCloses.Load(), r.decoderReleased.Load(), r.encoderCloses.Load())
	}
	if e := app.Use(context.Background(), func(desc frame.SurfaceDesc, h any) error {
		if desc.Size != size || !bytes.Equal(h.([]byte), r.packets[0]) {
			t.Fatal("retained texture invalidated after decoder closes")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	app.Close()
	if r.decoderReleased.Load() != 3 {
		t.Fatal("retained renderer lease not released")
	}
}
func TestNativeRFBRejectsUnnegotiatedAndPartialRequests(t *testing.T) {
	size := image.Pt(320, 180)
	bounds := image.Rectangle{Max: size}
	t.Run("unnegotiated", func(t *testing.T) {
		src := &surfaceFixtureSource{}
		src.publish(t, size, 1, nil)
		r := connectSurfaceFixture(t, src, nil, false, func(*surfaceFixtureRun) ClientConfig { return ClientConfig{AllowNone: true} })
		if e := r.c.Request(bounds, false); e != nil {
			t.Fatal(e)
		}
		if _, e := r.c.ReadUpdate(); e == nil {
			t.Fatal("native mode supplied CPU framebuffer")
		}
		if e := r.waitServer(t); !errors.Is(e, ErrNativeVideoRequired) {
			t.Fatal(e)
		}
		if src.cpu.Load() != 0 || r.calls.Load() != 0 {
			t.Fatal("unnegotiated request triggered pixels")
		}
	})
	t.Run("partial", func(t *testing.T) {
		src := &surfaceFixtureSource{}
		src.publish(t, size, 1, nil)
		r := connectSurfaceFixture(t, src, nil, false, nativeFixtureClient)
		if e := r.c.Request(image.Rect(0, 0, 16, 16), false); e != nil {
			t.Fatal(e)
		}
		if _, e := r.c.ReadSurfaceUpdate(); e == nil {
			t.Fatal("accepted partial request")
		}
		if e := r.waitServer(t); !errors.Is(e, ErrNativeVideoRequired) {
			t.Fatal(e)
		}
		if src.cpu.Load() != 0 || r.calls.Load() != 0 {
			t.Fatal("partial request triggered pixels")
		}
	})
}
func TestNativeRFBReleasesCaptureBeforeSlowWrite(t *testing.T) {
	size := image.Pt(320, 180)
	released := make(chan struct{})
	encoded := make(chan uint64, 1)
	src := &surfaceFixtureSource{}
	src.publish(t, size, 1, released)
	r := connectSurfaceFixture(t, src, encoded, false, nativeFixtureClient)
	if e := r.c.Request(image.Rectangle{Max: size}, false); e != nil {
		t.Fatal(e)
	}
	select {
	case id := <-encoded:
		if id != 1 {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("encoder not invoked")
	}
	// net.Pipe server cannot finish writing until the client reads. Publishing
	// a new surface must release the first native resource while wire is
	// blocked; only compressed bytes remain in the connection's writer.
	src.publish(t, size, 2, nil)
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("network backpressure pinned capture surface")
	}
	u, e := r.c.ReadSurfaceUpdate()
	if e != nil {
		t.Fatal(e)
	}
	u.Close()
	if src.cpu.Load() != 0 {
		t.Fatal("unexpected CPU snapshot")
	}
}
func TestNativeRFBResizeResetsDecoder(t *testing.T) {
	size := image.Pt(320, 180)
	large := image.Pt(640, 360)
	src := &surfaceFixtureSource{}
	src.publish(t, size, 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, nativeFixtureClient)
	r.request(t, image.Rectangle{Max: size}, false).Close()
	src.publish(t, large, 2, nil)
	u := r.request(t, image.Rectangle{Max: size}, true)
	if !u.Resized || u.Bounds != (image.Rectangle{Max: large}) || u.Frame.Surface != nil {
		t.Fatalf("unexpected resize %+v", u)
	}
	// The fixture decoder validates the compressed packet identity; this
	// tests RFB resize/reset ownership, not an actual differently sized
	// hardware picture.
	u = r.request(t, image.Rectangle{Max: large}, false)
	d, e := u.Frame.Surface.Desc()
	if e != nil || d.Size != large || u.Frame.Sequence != 2 || r.decoderCloses.Load() != 1 || r.resets.Load() != 2 {
		t.Fatalf("resize did not reset context: %+v %v", d, e)
	}
	u.Close()
	if src.cpu.Load() != 0 {
		t.Fatal("resize caused CPU allocation/readback")
	}
}
func TestNativeRFBDeviceLossDoesNotFallback(t *testing.T) {
	size := image.Pt(320, 180)
	src := &surfaceFixtureSource{}
	src.publish(t, size, 1, nil)
	r := connectSurfaceFixture(t, src, nil, true, nativeFixtureClient)
	r.request(t, image.Rectangle{Max: size}, false).Close()
	src.publish(t, size, 2, nil)
	if e := r.c.Request(image.Rectangle{Max: size}, true); e != nil {
		t.Fatal(e)
	}
	if _, e := r.c.ReadSurfaceUpdate(); e == nil {
		t.Fatal("device loss produced a framebuffer")
	}
	if e := r.waitServer(t); e == nil || src.cpu.Load() != 0 {
		t.Fatalf("device loss error/readback: %v %d", e, src.cpu.Load())
	}
}
func TestNativeRFBContinuousUpdatesAndNoCPU(t *testing.T) {
	size := image.Pt(320, 180)
	src := &surfaceFixtureSource{}
	src.publish(t, size, 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, func(r *surfaceFixtureRun) ClientConfig {
		c := nativeFixtureClient(r)
		c.ContinuousUpdates = true
		return c
	})
	r.request(t, image.Rectangle{Max: size}, false).Close()
	if supported, active := r.c.ContinuousUpdates(); !supported || !active {
		t.Fatal("native CU not active")
	}
	src.publish(t, size, 2, nil)
	// No additional framebuffer request; native server drives this update.
	u, e := r.c.ReadSurfaceUpdate()
	if e != nil {
		t.Fatal(e)
	}
	defer u.Close()
	if u.Frame.Surface == nil || u.Frame.Sequence != 2 || src.cpu.Load() != 0 {
		t.Fatal("native CU frame missing")
	}
}
func TestNativeClientRejectsStandardRawFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	d, _ := memory.New(picture(320, 180))
	defer d.Close()
	a, b := net.Pipe()
	go NewServer(d, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
	c, e := Connect(ctx, b, ClientConfig{AllowNone: true, H264SurfaceDecoder: func(context.Context, image.Point) (h264.SurfaceDecoder, error) {
		t.Fatal("native decoder should not open for Raw")
		return nil, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if e = c.Request(image.Rect(0, 0, 320, 180), false); e != nil {
		t.Fatal(e)
	}
	if _, e = c.ReadSurfaceUpdate(); !errors.Is(e, ErrNativeVideoRequired) {
		t.Fatalf("Raw fallback accepted: %v", e)
	}
	if c.buffer != nil {
		t.Fatal("native client allocated CPU frame for Raw")
	}
}
func TestNativeRFBRealH264CPUViewerInterop(t *testing.T) {
	if os.Getenv("GO_DESKTOP_H264_FFMPEG_TEST") != "1" {
		t.Skip("actual FFmpeg CPU test viewer is opt-in")
	}
	size := image.Pt(320, 180)
	src := &surfaceFixtureSource{}
	src.publish(t, size, 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, func(*surfaceFixtureRun) ClientConfig {
		return ClientConfig{AllowNone: true, H264Decoder: func(_ context.Context, size image.Point) (h264.Decoder, error) {
			return &actualDecoder{size: size}, nil
		}}
	})
	for i := 0; i < 2; i++ {
		if i > 0 {
			src.publish(t, size, uint64(i+1), nil)
		}
		n := r.stream.bytes.Load()
		u := request(t, r.c, image.Rectangle{Max: size}, i > 0)
		if r.stream.bytes.Load()-n != int64(len(r.packets[i])+24) {
			t.Fatal("not actual ID50 fixture wire bytes")
		}
		want := videoPicture(i > 0)
		if fn := os.Getenv("GO_DESKTOP_NATIVE_RFB_SCREENSHOT"); fn != "" && i == 1 {
			im := image.NewNRGBA(u.Buffer.Bounds())
			for y := 0; y < u.Buffer.Height; y++ {
				for x := 0; x < u.Buffer.Width; x++ {
					p := u.Buffer.Row(y, x, 1)
					j := y*im.Stride + x*4
					im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = p[2], p[1], p[0], 255
				}
			}
			f, e := os.Create(fn)
			if e != nil {
				t.Fatal(e)
			}
			e = png.Encode(f, im)
			f.Close()
			if e != nil {
				t.Fatal(e)
			}
		}
		for _, pt := range []image.Point{{X: 70, Y: 75}, {X: 200, Y: 70}, {X: 10, Y: 10}, {X: 30, Y: 30}} {
			a, b := want.Row(pt.Y, pt.X, 1), u.Buffer.Row(pt.Y, pt.X, 1)
			for k := 0; k < 3; k++ {
				d := int(a[k]) - int(b[k])
				if d > 10 || d < -10 {
					t.Fatalf("actual CPU decoder pixel mismatch %v %v", a, b)
				}
			}
		}
	}
	if src.cpu.Load() != 0 {
		t.Fatal("actual CPU RFB viewer caused server native readback")
	}
	t.Log("PASS actual Annex-B IDR and dependent picture through native-source RFB encoding 50 to independent FFmpeg CPU decode; no server CPU snapshot")
}

func TestNativeRFBReleasesInvalidDecodedSurface(t *testing.T) {
	src := &surfaceFixtureSource{}
	size := image.Pt(320, 180)
	src.publish(t, size, 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, func(r *surfaceFixtureRun) ClientConfig {
		return ClientConfig{AllowNone: true, H264SurfaceDecoder: func(_ context.Context, size image.Point) (h264.SurfaceDecoder, error) {
			return &surfaceFixtureDecoder{packets: r.packets, size: size, closed: &r.decoderCloses, released: &r.decoderReleased, badSize: true}, nil
		}}
	})
	if e := r.c.Request(image.Rectangle{Max: size}, false); e != nil {
		t.Fatal(e)
	}
	if _, e := r.c.ReadSurfaceUpdate(); e == nil {
		t.Fatal("accepted incompatible texture dimensions")
	}
	if r.decoderReleased.Load() != 1 || r.decoderCloses.Load() != 1 {
		t.Fatalf("invalid decoded texture leaked: %d %d", r.decoderReleased.Load(), r.decoderCloses.Load())
	}
}
func TestNativeRFBRunSurfaceRendererRetention(t *testing.T) {
	src := &surfaceFixtureSource{}
	src.publish(t, image.Pt(320, 180), 1, nil)
	r := connectSurfaceFixture(t, src, nil, false, nativeFixtureClient)
	done := errors.New("renderer stopped")
	var retained *frame.Surface
	e := r.c.RunSurface(context.Background(), func(u SurfaceUpdate) error {
		var e error
		retained, e = u.Frame.Surface.Retain()
		if e != nil {
			return e
		}
		return done
	})
	if !errors.Is(e, done) || retained == nil {
		t.Fatalf("render stopped incorrectly: %v", e)
	}
	if r.decoderReleased.Load() != 0 || r.decoderCloses.Load() != 1 {
		t.Fatalf("renderer texture invalidated or decoder leaked")
	}
	if e = retained.Use(context.Background(), func(_ frame.SurfaceDesc, h any) error { return nil }); e != nil {
		t.Fatal(e)
	}
	retained.Close()
	if r.decoderReleased.Load() != 1 {
		t.Fatal("renderer reference leaked")
	}
}
