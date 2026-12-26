package rfb

import (
	"bytes"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

type noVideo struct{}

func (noVideo) Encode(context.Context, frame.Frame, bool) ([]byte, error) {
	return nil, errors.New("fixture GPU unavailable")
}
func (noVideo) Close() error { return nil }

type noDecoder struct{}

func (noDecoder) Decode(context.Context, []byte) (*frame.Buffer, error) {
	return nil, errors.New("video must not be emitted")
}
func (noDecoder) Close() error { return nil }
func TestH264UnavailableFallsBackAndNoNegotiation(t *testing.T) {
	src := picture(32, 32)
	var calls atomic.Int32
	factory := func(context.Context, image.Point) (h264.Encoder, error) { calls.Add(1); return noVideo{}, nil }
	s := connectTest(t, src, ClientConfig{AllowNone: true}, ServerConfig{AllowNone: true, H264Encoder: factory}, false)
	assertPixels(t, src, request(t, s.c, src.Bounds(), false).Buffer)
	if calls.Load() != 0 {
		t.Fatal("unnegotiated codec opened")
	}
	v := connectTest(t, src, ClientConfig{AllowNone: true, H264Decoder: func(context.Context, image.Point) (h264.Decoder, error) { return noDecoder{}, nil }}, ServerConfig{AllowNone: true, H264Encoder: factory}, false)
	assertPixels(t, src, request(t, v.c, src.Bounds(), false).Buffer)
	if calls.Load() != 1 {
		t.Fatal("expected one attempt")
	}
	next := src.Clone()
	next.Pix[0] ^= 255
	v.d.Publish(next)
	assertPixels(t, next, request(t, v.c, next.Bounds(), true).Buffer)
	if calls.Load() != 1 {
		t.Fatal("failed video retried")
	}
}

type actualEncoder struct {
	packets [][]byte
	i       int
}

func (e *actualEncoder) Encode(_ context.Context, _ frame.Frame, reset bool) ([]byte, error) {
	if reset && e.i != 0 {
		return nil, errors.New("unexpected reset")
	}
	if e.i >= len(e.packets) {
		return nil, errors.New("intentional injected device loss")
	}
	p := e.packets[e.i]
	e.i++
	return p, nil
}
func (e *actualEncoder) Close() error { return nil }

type actualDecoder struct {
	body []byte
	size image.Point
}

func (d *actualDecoder) Decode(ctx context.Context, p []byte) (*frame.Buffer, error) {
	d.body = append(d.body, p...)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-f", "rawvideo", "-pix_fmt", "bgra", "-threads", "1", "pipe:1")
	cmd.Stdin = bytes.NewReader(d.body)
	raw, e := cmd.Output()
	if e != nil {
		return nil, e
	}
	n := d.size.X * d.size.Y * 4
	if len(raw) < n {
		return nil, errors.New("no decoded frame")
	}
	b, e := frame.New(d.size.X, d.size.Y, 0)
	if e != nil {
		return nil, e
	}
	copy(b.Pix, raw[len(raw)-n:])
	return b, nil
}
func (d *actualDecoder) Close() error { return nil }
func videoPicture(change bool) *frame.Buffer {
	b, _ := frame.New(320, 180, 0)
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			j := y*b.Stride + x*4
			r, g, bl := byte(16), byte(35), byte(54)
			if x > 20 && x < 300 && y > 20 && y < 160 {
				r, g, bl = 236, 244, 250
			}
			if x > 40 && x < 140 && y > 45 && y < 105 {
				r, g, bl = 32, 70, 107
				if change {
					r, g, bl = 19, 111, 99
				}
			}
			if x > 170 && x < 280 && y > 40 && y < 140 {
				r, g, bl = 197, 220, 238
			}
			b.Pix[j], b.Pix[j+1], b.Pix[j+2], b.Pix[j+3] = bl, g, r, 255
		}
	}
	return b
}
func splitAUD(p []byte) [][]byte {
	var starts []int
	for i := 0; i+4 < len(p); i++ {
		if p[i] != 0 || p[i+1] != 0 {
			continue
		}
		j := i + 2
		if p[j] == 0 {
			j++
		}
		if p[j] == 1 && p[j+1]&31 == 9 {
			starts = append(starts, i)
			i = j + 1
		}
	}
	if len(starts) < 2 {
		return nil
	}
	var out [][]byte
	for i, b := range starts {
		if i == 0 {
			b = 0
		}
		end := len(p)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		out = append(out, p[b:end])
	}
	return out
}
func TestActualH264FFmpegFixture(t *testing.T) {
	if os.Getenv("GO_DESKTOP_H264_FFMPEG_TEST") != "1" {
		t.Skip("requires explicit external software FFmpeg fixture, not runtime dependency")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, b := videoPicture(false), videoPicture(true)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "rawvideo", "-pixel_format", "bgra", "-video_size", strconv.Itoa(a.Width)+"x"+strconv.Itoa(a.Height), "-framerate", "30", "-i", "pipe:0", "-frames:v", "2", "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "30", "-sc_threshold", "0", "-x264-params", "aud=1", "-f", "h264", "pipe:1")
	cmd.Stdin = bytes.NewReader(append(append([]byte(nil), a.Pix...), b.Pix...))
	raw, e := cmd.Output()
	if e != nil {
		t.Fatal(e)
	}
	packets := splitAUD(raw)
	if len(packets) != 2 {
		t.Fatalf("expected 2 access units, got %d", len(packets))
	}
	if e = h264.ValidateStart(packets[0]); e != nil {
		t.Fatal(e)
	}
	if h264.ValidateStart(packets[1]) == nil {
		t.Fatal("second fixture unexpectedly independent")
	}
	t.Logf("actual software baseline Annex B IDR=%d bytes, inter=%d bytes", len(packets[0]), len(packets[1]))
	d, _ := memory.New(a)
	defer d.Close()
	left, right := net.Pipe()
	go NewServer(d, ServerConfig{AllowNone: true, H264Encoder: func(context.Context, image.Point) (h264.Encoder, error) { return &actualEncoder{packets: packets}, nil }}).ServeConn(ctx, left)
	stream := &readCounter{ReadWriteCloser: right}
	c, e := Connect(ctx, stream, ClientConfig{AllowNone: true, H264Decoder: func(_ context.Context, size image.Point) (h264.Decoder, error) {
		return &actualDecoder{size: size}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	verify := func(expect, got *frame.Buffer) {
		for _, pt := range []image.Point{{X: 70, Y: 75}, {X: 200, Y: 70}, {X: 10, Y: 10}, {X: 30, Y: 30}} {
			x, y := expect.Row(pt.Y, pt.X, 1), got.Row(pt.Y, pt.X, 1)
			for k := 0; k < 3; k++ {
				delta := int(x[k]) - int(y[k])
				if delta > 10 || delta < -10 {
					t.Fatalf("H264 color mismatch %v want=%v got=%v", pt, x, y)
				}
			}
		}
	}
	n := stream.bytes.Load()
	u := request(t, c, a.Bounds(), false)
	verify(a, u.Buffer)
	if stream.bytes.Load()-n != int64(len(packets[0])+24) {
		t.Fatal("did not actually send ID50")
	}
	d.Publish(b)
	n = stream.bytes.Load()
	u = request(t, c, b.Bounds(), true)
	verify(b, u.Buffer)
	if stream.bytes.Load()-n != int64(len(packets[1])+24) {
		t.Fatal("inter packet not sent as ID50")
	}
	if fn := os.Getenv("GO_DESKTOP_H264_SCREENSHOT"); fn != "" {
		im := image.NewNRGBA(u.Buffer.Bounds())
		for y := 0; y < u.Buffer.Height; y++ {
			for x := 0; x < u.Buffer.Width; x++ {
				p := u.Buffer.Row(y, x, 1)
				i := y*im.Stride + x*4
				im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = p[2], p[1], p[0], 255
			}
		}
		f, e := os.Create(fn)
		if e != nil {
			t.Fatal(e)
		}
		if e = png.Encode(f, im); e != nil {
			t.Fatal(e)
		}
		f.Close()
	}
	third := b.Clone()
	third.Pix[0] ^= 255
	d.Publish(third)
	assertPixels(t, third, request(t, c, third.Bounds(), true).Buffer)
	t.Log("PASS H264 ID50 reset + dependent frame + device-loss full lossless fallback")
}
