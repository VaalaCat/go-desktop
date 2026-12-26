package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// Commands below are independent test oracles. Neither SDK side needs FFmpeg.
type avcTestEncoder struct {
	tool  string
	size  image.Point
	calls *atomic.Int32
}

func (e *avcTestEncoder) Encode(ctx context.Context, f frame.Frame, reset bool) ([]byte, error) {
	e.calls.Add(1)
	cmd := exec.CommandContext(ctx, e.tool, "-nostdin", "-v", "error", "-f", "rawvideo", "-pix_fmt", "bgra", "-s", fmt.Sprintf("%dx%d", e.size.X, e.size.Y), "-i", "pipe:0", "-frames:v", "1", "-threads", "1", "-c:v", "libx264", "-profile:v", "baseline", "-vf", "scale=out_color_matrix=bt709:out_range=full", "-pix_fmt", "yuvj420p", "-color_range", "pc", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-tune", "zerolatency", "-g", "1", "-f", "h264", "pipe:1")
	cmd.Stdin = bytes.NewReader(f.Buffer.Pix)
	return cmd.Output()
}
func (e *avcTestEncoder) Close() error { return nil }

type avcTestDecoder struct{ tool string }

func (d *avcTestDecoder) Decode(ctx context.Context, au []byte) (*image.YCbCr, error) {
	cmd := exec.CommandContext(ctx, d.tool, "-nostdin", "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0", "-pix_fmt", "yuvj420p", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = bytes.NewReader(au)
	v, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	const w, h = 320, 192
	if len(v) != w*h*3/2 {
		return nil, fmt.Errorf("bad decoded dimensions: %d", len(v))
	}
	p := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	copy(p.Y, v)
	copy(p.Cb, v[w*h:])
	copy(p.Cr, v[w*h+w*h/4:])
	return p, nil
}
func (d *avcTestDecoder) Close() error { return nil }

func TestRealRDPAVC420Server(t *testing.T) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("independent reference tool unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	mk := func(b, g, r byte) *frame.Buffer {
		f, _ := frame.New(320, 180, 0)
		for i := 0; i < len(f.Pix); i += 4 {
			f.Pix[i], f.Pix[i+1], f.Pix[i+2], f.Pix[i+3] = b, g, r, 255
		}
		// Synthetic color bars in four corners verify region placement as
		// well as the changed center. They are not a user desktop recording.
		for i, rect := range []image.Rectangle{image.Rect(8, 8, 80, 60), image.Rect(240, 8, 312, 60), image.Rect(8, 120, 80, 172), image.Rect(240, 120, 312, 172)} {
			c := [][3]byte{{30, 160, 40}, {160, 40, 30}, {45, 45, 190}, {200, 200, 200}}[i]
			for y := rect.Min.Y; y < rect.Max.Y; y++ {
				row := f.Row(y, rect.Min.X, rect.Dx())
				for pos := 0; pos < len(row); pos += 4 {
					row[pos], row[pos+1], row[pos+2], row[pos+3] = c[0], c[1], c[2], 255
				}
			}
		}
		return f
	}
	a, b := mk(20, 80, 160), mk(120, 50, 30)
	d, err := memory.New(a)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	tlsCfg, pin := cert(t)
	var calls atomic.Int32
	s, err := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
		if ci.User != "fixture" || ci.Password != "test-only" {
			return errors.New("fixture auth")
		}
		return nil
	}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AVC420Encoder: func(_ context.Context, size image.Point) (h264.Encoder, error) {
		if size != image.Pt(320, 192) {
			return nil, fmt.Errorf("bad padded size %v", size)
		}
		return &avcTestEncoder{tool, size, &calls}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, e := ln.Accept()
		if e == nil {
			e = s.ServeConn(ctx, fragmentConn{conn})
		}
		done <- e
	}()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(ctx, fragmentConn{conn}, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 320, Height: 180, EnableGFX: true, H264Decoder: func(context.Context) (h264.YCbCrDecoder, error) { return &avcTestDecoder{tool}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	wait := func(want *frame.Buffer, minCount uint64) *frame.Buffer {
		for ctx.Err() == nil {
			f, e := c.ReadFrame(150 * time.Millisecond)
			if errors.Is(e, client.ErrNoUpdate) {
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			if c.GFXVideoUpdates() < minCount || f.Buffer.Bounds() != want.Bounds() {
				continue
			}
			good := true
			for _, pt := range []image.Point{{160, 90}, {40, 32}, {280, 32}, {40, 144}, {280, 144}} {
				v, w := f.Buffer.Row(pt.Y, pt.X, 1), want.Row(pt.Y, pt.X, 1)
				for i := 0; i < 3; i++ {
					delta := int(v[i]) - int(w[i])
					if delta < -8 || delta > 8 {
						good = false
					}
				}
				if !good {
					t.Logf("decoded pixel %v at %v want %v", v, pt, w)
					break
				}
			}
			if good {
				return f.Buffer
			}

		}
		t.Fatal("no expected AVC420 picture")
		return nil
	}
	wait(a, 1)
	if err = d.Publish(b); err != nil {
		t.Fatal(err)
	}
	f := wait(b, 2)
	if calls.Load() != 2 {
		t.Fatalf("expected 2 changed frames, got %d encodes", calls.Load())
	}
	if path := os.Getenv("GO_DESKTOP_RDP_AVC_SCREENSHOT"); path != "" {
		h, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		img := image.NewRGBA(f.Bounds())
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = f.Pix[i+2], f.Pix[i+1], f.Pix[i], 255
		}
		e = png.Encode(h, img)
		h.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	c.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not terminate")
	}
	t.Log("PASS two actual AVC420 GFX encoded/decoded updates, padded dimensions cropped to visible desktop")
}

func TestRealRDPAVC420ServerFallback(t *testing.T) {
	for _, peerAVC := range []bool{false, true} {
		t.Run(fmt.Sprintf("peerAVC=%v", peerAVC), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			b := gfxFixture(t, 1)
			d, e := memory.New(b)
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			tlsCfg, pin := cert(t)
			var opened atomic.Int32
			s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(context.Context, *yard.ConnInfo) error { return nil }, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AVC420Encoder: func(context.Context, image.Point) (h264.Encoder, error) {
				opened.Add(1)
				return nil, errors.New("test hardware unavailable")
			}})
			if e != nil {
				t.Fatal(e)
			}
			ln, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer ln.Close()
			done := make(chan error, 1)
			go func() {
				conn, e := ln.Accept()
				if e == nil {
					e = s.ServeConn(ctx, fragmentConn{conn})
				}
				done <- e
			}()
			cfg := client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: b.Width, Height: b.Height, EnableGFX: true}
			if peerAVC {
				cfg.H264Decoder = func(context.Context) (h264.YCbCrDecoder, error) { return nil, errors.New("decoder must not be opened") }
			}
			conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			if e != nil {
				t.Fatal(e)
			}
			c, e := client.Connect(ctx, fragmentConn{conn}, cfg)
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			exact := false
			for ctx.Err() == nil {
				f, e := c.ReadFrame(150 * time.Millisecond)
				if errors.Is(e, client.ErrNoUpdate) {
					continue
				}
				if e != nil {
					t.Fatal(e)
				}
				if c.GFXActive() && bytes.Equal(f.Buffer.Pix, b.Pix) {
					exact = true
					break
				}
			}
			want := int32(0)
			if peerAVC {
				want = 1
			}
			if !exact || opened.Load() != want || c.GFXVideoUpdates() != 0 {
				t.Fatalf("fallback wrong exact=%v opened=%d expected=%d", exact, opened.Load(), want)
			}
			c.Close()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("connection open")
			}
		})
	}
}
