package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
)

func mixedGFXPicture(t *testing.T, phase bool) *frame.Buffer {
	t.Helper()
	f, err := frame.New(320, 180, 0)
	if err != nil {
		t.Fatal(err)
	}
	rng := uint64(1749)
	for y := 0; y < f.Height; y++ {
		row := f.Row(y, 0, f.Width)
		for x := 0; x < f.Width; x++ {
			r, g, b := byte(235), byte(235), byte(235)
			if phase && x < 128 && y%13 < 5 && x%11 < 6 {
				r, g, b = 18, 65, 192
			}
			if phase && x >= 192 {
				rng ^= rng << 13
				rng ^= rng >> 7
				rng ^= rng << 17
				r, g, b = byte(rng), byte(rng>>8), byte(rng>>16)
			}
			row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = b, g, r, 255
		}
	}
	return f
}

func TestRealRDPMixedGraphicsKeepsTextExact(t *testing.T) {
	for _, mode := range []string{"progressive", "avc420", "avc420-planar", "avc444v2"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			initial, mixed := mixedGFXPicture(t, false), mixedGFXPicture(t, true)
			d, err := memory.New(initial)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			tlsCfg, pin := cert(t)
			sc := server.ServerConfig{FrameInterval: time.Second, TLSConfig: tlsCfg, Authorize: func(context.Context, *server.ConnInfo) error { return nil }, Open: func(context.Context, *server.ConnInfo) (desktop.Desktop, error) { return d, nil }}
			cc := client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 320, Height: 180}
			var calls, resets, closes atomic.Int32
			if mode != "progressive" {
				tool, e := exec.LookPath("ffmpeg")
				if e != nil {
					t.Skip("independent AVC reference unavailable")
				}
				if mode == "avc420" {
					sc.AVC420Encoder = func(_ context.Context, size image.Point) (h264.Encoder, error) {
						return &avcTestEncoder{tool, size, &calls}, nil
					}
					cc.H264Decoder = func(context.Context) (h264.YCbCrDecoder, error) { return &avcTestDecoder{tool}, nil }
				} else if mode == "avc420-planar" {
					sc.AVC420Encoder = server.AVC420FromYCbCr(func(_ context.Context, size image.Point) (h264.YCbCrEncoder, error) {
						return &planarOracle{tool, size, &calls, &resets, &closes, 0}, nil
					})
					cc.H264Decoder = func(context.Context) (h264.YCbCrDecoder, error) {
						return &planarOracleDecoder{tool, image.Pt(320, 192)}, nil
					}
				} else {
					sc.PreferAVC444V2 = true
					sc.AVC444Encoder = func(_ context.Context, size image.Point) (h264.YCbCrEncoder, error) {
						return &planarOracle{tool, size, &calls, &resets, &closes, 0}, nil
					}
					cc.H264Decoder = func(context.Context) (h264.YCbCrDecoder, error) {
						return &planarOracleDecoder{tool, image.Pt(320, 192)}, nil
					}
				}
			}
			s, err := server.NewServer(sc)
			if err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ended := make(chan error, 1)
			go func() {
				raw, e := ln.Accept()
				if e == nil {
					e = s.ServeConn(ctx, raw)
				}
				ended <- e
			}()
			raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			c, err := client.Connect(ctx, raw, cc)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { c.Close(); cancel(); <-ended }()
			next := func() *frame.Buffer {
				t.Helper()
				for ctx.Err() == nil {
					f, e := c.ReadFrame(100 * time.Millisecond)
					if errors.Is(e, client.ErrNoUpdate) {
						continue
					}
					if e != nil {
						t.Fatal(e)
					}
					return f.Buffer
				}
				t.Fatal(ctx.Err())
				return nil
			}
			f := next()
			if !c.GFXActive() || !bytes.Equal(f.Pix, initial.Pix) {
				t.Fatal("default GFX initial exact image not established")
			}
			if err = d.PublishOwned(mixed); err != nil {
				t.Fatal(err)
			}
			f = next()
			text := image.Rect(0, 0, 192, 180)
			photo := image.Rect(192, 0, 320, 180)
			same := func(a, b *frame.Buffer, r image.Rectangle) bool {
				for y := r.Min.Y; y < r.Max.Y; y++ {
					if !bytes.Equal(a.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx())) {
						return false
					}
				}
				return true
			}
			if !same(f, mixed, text) {
				t.Fatal("structured colored text or unchanged strip was blurred")
			}
			if mode != "progressive" && c.GFXVideoUpdates() == 0 {
				t.Fatal("no regional AVC codec used")
			}
			if same(f, mixed, photo) {
				t.Fatal("fixture did not send approximate photo")
			}
			t.Logf("%s: exact text alongside photo, decoded video pictures=%d", mode, c.GFXVideoUpdates())
			// Keep text changing while the photo stays static. Its exact
			// repair must not depend on the entire desktop becoming idle.
			var last *frame.Buffer
			restored := false
			for i := 0; i < 16; i++ {
				last = mixed.Clone()
				last.Row(5, 5, 1)[0] = byte(i + 1)
				if err = d.PublishOwned(last); err != nil {
					t.Fatal(err)
				}
				time.Sleep(50 * time.Millisecond)
				f = next()
				if same(f, mixed, photo) {
					restored = true
					break
				}
			}
			if !restored {
				t.Fatal("stationary photo remained lossy while text changed")
			}
			for !bytes.Equal(f.Pix, last.Pix) {
				f = next()
			}
			if mode != "progressive" && calls.Load() > 2 {
				t.Fatal(fmt.Sprintf("text-only edits opened extra video output: %d", calls.Load()))
			}
			t.Log("lossless reconstruction of stationary photo and changing text")
		})
	}
}
