package rfb

import (
	"context"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
)

// Pair two immutable views of the same capture. Native handle is simulated,
// but the encoder returns real Annex-B IDR and dependent access units.
type pairedCapture struct {
	mu                 sync.Mutex
	store              frame.SurfaceStore
	pixels             frame.Frame
	surfaces, released atomic.Int32
	mismatch           atomic.Bool
}

func (p *pairedCapture) publish(t *testing.T, b *frame.Buffer) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	seq := p.pixels.Sequence + 1
	when := time.Now()
	lease, err := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: b.Bounds().Size()}, seq, nil, func() { p.released.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := p.store.Publish(frame.SurfaceFrame{Surface: lease, Sequence: seq, Time: when}); err != nil {
		t.Fatal(err)
	}
	p.pixels = frame.Frame{Buffer: b, Sequence: seq, Time: when}
}
func (p *pairedCapture) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f, ch, e := p.store.SnapshotSurface(ctx)
	defer f.Close()
	return p.pixels, ch, e
}
func (p *pairedCapture) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	p.surfaces.Add(1)
	f, ch, err := p.store.SnapshotSurface(ctx)
	if p.mismatch.Load() {
		f.Time = f.Time.Add(time.Nanosecond)
	}
	return f, ch, err
}
func connectPaired(t *testing.T, p *pairedCapture, cfg ClientConfig, failSecond bool) *surfaceFixtureRun {
	t.Helper()
	r := &surfaceFixtureRun{serverDone: make(chan error, 1), packets: packetsFixture(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	left, right := net.Pipe()
	s := NewServer(p, ServerConfig{AllowNone: true, AdaptiveVideo: &AdaptiveVideoPolicy{EnterFraction: .05, ExitFraction: .01, EnterFrames: 1, IdleRepair: 40 * time.Millisecond}, H264SurfaceEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
		return &surfaceFixtureEncoder{packets: r.packets, calls: &r.calls, resets: &r.resets, closes: &r.encoderCloses, failSecond: failSecond}, nil
	}})
	go func() { r.serverDone <- s.ServeConn(ctx, fragmented{left, 89}) }()
	r.stream = &readCounter{ReadWriteCloser: fragmented{right, 97}}
	var e error
	r.c, e = Connect(ctx, r.stream, cfg)
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	t.Cleanup(func() {
		r.c.Close()
		cancel()
		left.Close()
		right.Close()
		p.store.Close()
		r.waitServer(t)
	})
	return r
}
func invertVideoPicture(b *frame.Buffer) *frame.Buffer {
	out := b.Clone()
	for i := 0; i < len(out.Pix); i += 4 {
		out.Pix[i] ^= 255
		out.Pix[i+1] ^= 255
		out.Pix[i+2] ^= 255
	}
	return out
}
func hybridClientConfig() ClientConfig {
	return ClientConfig{AllowNone: true, H264Decoder: func(_ context.Context, size image.Point) (h264.Decoder, error) { return hybridDecoder{size}, nil }}
}
func TestAdaptiveNativeRFBRepairResetAndMismatch(t *testing.T) {
	for _, encoding := range []string{"Tight", "ZRLE", "Raw"} {
		t.Run(encoding, func(t *testing.T) {
			p := &pairedCapture{}
			a, b := videoPicture(false), videoPicture(true)
			initial := invertVideoPicture(a)
			p.publish(t, initial)
			cfg := hybridClientConfig()
			cfg.PreferTight = encoding == "Tight"
			cfg.DisableTight = encoding != "Tight"
			cfg.DisableZRLE = encoding != "ZRLE"
			r := connectPaired(t, p, cfg, false)
			bounds := a.Bounds()
			assertPixels(t, initial, request(t, r.c, bounds, false).Buffer)
			p.publish(t, a)
			n := r.stream.bytes.Load()
			u := request(t, r.c, bounds, true)
			if r.calls.Load() != 1 || r.stream.bytes.Load()-n != int64(len(r.packets[0])+24) || u.Buffer.Pix[0] != 99 {
				t.Fatal("no standard ID50 IDR")
			}
			p.publish(t, b)
			n = r.stream.bytes.Load()
			request(t, r.c, bounds, true)
			if r.calls.Load() != 2 || r.resets.Load() != 1 || r.stream.bytes.Load()-n != int64(len(r.packets[1])+24) {
				t.Fatal("no dependent ID50")
			}
			begin := time.Now()
			assertPixels(t, b, request(t, r.c, bounds, true).Buffer)
			if time.Since(begin) < 20*time.Millisecond || r.encoderCloses.Load() != 1 {
				t.Fatal("idle repair did not close native context")
			}
			p.publish(t, initial)
			p.mismatch.Store(true)
			assertPixels(t, initial, request(t, r.c, bounds, true).Buffer)
			if r.calls.Load() != 2 {
				t.Fatal("mismatched capture encoded")
			}
			p.mismatch.Store(false)
			p.publish(t, a)
			n = r.stream.bytes.Load()
			request(t, r.c, bounds, true)
			if r.resets.Load() != 2 || r.stream.bytes.Load()-n != int64(len(r.packets[0])+24) {
				t.Fatal("restart missing independent IDR")
			}
			// A full non-incremental request forces immediate exact repair.
			assertPixels(t, a, request(t, r.c, bounds, false).Buffer)
			if r.encoderCloses.Load() != 2 {
				t.Fatal("repair did not release encoder")
			}
			if p.released.Load() != 4 {
				t.Fatalf("capture lease leaked before transport: released %d", p.released.Load())
			}
		})
	}
}
func TestAdaptiveNativeRFBTraditionalAndDeviceLoss(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "DeviceLoss", true: "Legacy"}[legacy], func(t *testing.T) {
			p := &pairedCapture{}
			a, b := videoPicture(false), videoPicture(true)
			initial := invertVideoPicture(a)
			p.publish(t, initial)
			cfg := hybridClientConfig()
			if legacy {
				cfg.H264Decoder = nil
			}
			r := connectPaired(t, p, cfg, true)
			assertPixels(t, initial, request(t, r.c, a.Bounds(), false).Buffer)
			p.publish(t, a)
			u := request(t, r.c, a.Bounds(), true)
			if legacy {
				assertPixels(t, a, u.Buffer)
			}
			p.publish(t, b)
			assertPixels(t, b, request(t, r.c, b.Bounds(), true).Buffer)
			p.publish(t, initial)
			assertPixels(t, initial, request(t, r.c, a.Bounds(), true).Buffer)
			if legacy && (p.surfaces.Load() != 0 || r.calls.Load() != 0) {
				t.Fatal("legacy requested surface")
			}
			if !legacy && (r.calls.Load() != 2 || r.encoderCloses.Load() != 1) {
				t.Fatal("device loss retried or not repaired")
			}
		})
	}
}

// Save the actual decoded client framebuffer, not a source-side rendering.
func saveAdaptiveEvidence(t *testing.T, b *frame.Buffer, name string) {
	t.Helper()
	dir := os.Getenv("GO_DESKTOP_ADAPTIVE_EVIDENCE")
	if dir == "" {
		return
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	im := image.NewNRGBA(b.Bounds())
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := b.Row(y, x, 1)
			i := y*im.Stride + x*4
			im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = p[2], p[1], p[0], p[3]
		}
	}
	f, e := os.Create(filepath.Join(dir, name))
	if e != nil {
		t.Fatal(e)
	}
	if e = png.Encode(f, im); e != nil {
		f.Close()
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
}

func TestAdaptiveNativeRFBIndependentFFmpeg(t *testing.T) {
	if os.Getenv("GO_DESKTOP_H264_FFMPEG_TEST") != "1" {
		t.Skip("opt-in external FFmpeg")
	}
	p := &pairedCapture{}
	a, b := videoPicture(false), videoPicture(true)
	initial := invertVideoPicture(a)
	p.publish(t, initial)
	r := connectPaired(t, p, ClientConfig{AllowNone: true, PreferTight: true, H264Decoder: func(_ context.Context, size image.Point) (h264.Decoder, error) {
		return &actualDecoder{size: size}, nil
	}}, false)
	assertPixels(t, initial, request(t, r.c, a.Bounds(), false).Buffer)
	for i, f := range []*frame.Buffer{a, b} {
		p.publish(t, f)
		n := r.stream.bytes.Load()
		u := request(t, r.c, f.Bounds(), true)
		if r.stream.bytes.Load()-n != int64(len(r.packets[i])+24) {
			t.Fatal("not ID50 wire")
		}
		if i == 1 {
			saveAdaptiveEvidence(t, u.Buffer, "video-decoded.png")
		}
		for _, pt := range []image.Point{{X: 70, Y: 75}, {X: 200, Y: 70}, {X: 10, Y: 10}, {X: 30, Y: 30}} {
			want, got := f.Row(pt.Y, pt.X, 1), u.Buffer.Row(pt.Y, pt.X, 1)
			for k := 0; k < 3; k++ {
				d := int(want[k]) - int(got[k])
				if d > 10 || d < -10 {
					t.Fatalf("FFmpeg mismatch %v %v", want, got)
				}
			}
		}
	}
	repaired := request(t, r.c, b.Bounds(), true)
	assertPixels(t, b, repaired.Buffer)
	saveAdaptiveEvidence(t, repaired.Buffer, "lossless-repair-decoded.png")
	p.publish(t, a)
	request(t, r.c, a.Bounds(), true)
	assertPixels(t, a, request(t, r.c, a.Bounds(), false).Buffer)
	if r.resets.Load() != 2 {
		t.Fatal("missing restart IDR")
	}
	t.Log("actual Annex-B IDR/dependent/reset through standard RFB and independent FFmpeg; exact CPU repair after both video intervals")
}

func TestAdaptiveNativeRFBPartialRepairBeforeRestart(t *testing.T) {
	p := &pairedCapture{}
	a, b := videoPicture(false), videoPicture(true)
	initial := invertVideoPicture(a)
	p.publish(t, initial)
	r := connectPaired(t, p, hybridClientConfig(), false)
	assertPixels(t, initial, request(t, r.c, a.Bounds(), false).Buffer)
	p.publish(t, a)
	request(t, r.c, a.Bounds(), true)
	if r.calls.Load() != 1 {
		t.Fatal("video did not start")
	}
	part := image.Rect(11, 10, 31, 35)
	u := request(t, r.c, part, true)
	for y := part.Min.Y; y < part.Max.Y; y++ {
		if string(u.Buffer.Row(y, part.Min.X, part.Dx())) != string(a.Row(y, part.Min.X, part.Dx())) {
			t.Fatal("partial repair incorrect")
		}
	}
	if r.encoderCloses.Load() != 1 {
		t.Fatal("partial request did not close video")
	}
	p.publish(t, b)
	// Even dense motion may not re-enter video with an incomplete lossless baseline.
	assertPixels(t, b, request(t, r.c, b.Bounds(), true).Buffer)
	if r.calls.Load() != 1 {
		t.Fatal("video reentered before lossless baseline repaired")
	}
	p.publish(t, a)
	request(t, r.c, a.Bounds(), true)
	if r.resets.Load() != 2 {
		t.Fatal("subsequent video restart missing IDR")
	}
}
