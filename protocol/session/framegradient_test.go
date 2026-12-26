package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

func textureFrame(k int) *frame.Buffer {
	const w, h = 640, 360
	f, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		row := f.Row(y, 0, w)
		for x := 0; x < w; x++ {
			i := x * 4
			row[i], row[i+1], row[i+2], row[i+3] = byte((x+k*7)^y), byte(y*2+k*3), byte(x/2+y/3+k*11), 255
		}
	}
	return f
}
func TestFrameGradientExactAlphaFallbackAndCorruption(t *testing.T) {
	a, b := textureFrame(0), textureFrame(1)
	e := FrameEncoder{EnableGradient: true}
	d := FrameDecoder{EnableGradient: true}
	prior := encodeFrameFixture(t, FrameEncoder{}, frameCodecPixels(a, 1, 0, nil), 0)
	p := encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)
	if testWireMode(p, 0) != frameGradient || len(p) > 16000 {
		t.Fatalf("gradient not selected or excessive: mode=%d bytes=%d", testWireMode(p, 0), len(p))
	}
	t.Logf("exact texture full baseline=%d B, negotiated gradient=%d B", len(prior), len(p))
	old := applyFrameFixture(t, &d, p, a, 1)
	var disabled FrameDecoder
	if _, err := disabled.Apply(p); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("unnegotiated gradient accepted: %v", err)
	}
	// Delta gradient rectangle starts at nonzero coordinates: boundary state
	// must reset relative to the rectangle, never sample old destination pixels.
	r := image.Rect(11, 19, 621, 341)
	delta := a.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(delta.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
	}
	p = encodeFrameFixture(t, e, frameCodecPixels(delta, 2, 1, []image.Rectangle{r}), 1)
	if testWireMode(p, 0) != frameGradient {
		t.Fatal("gradient delta not selected")
	}
	corrupt := bytes.Clone(p)
	corrupt[len(corrupt)-5] ^= 1
	reFrameCRC(corrupt)
	if _, err := d.Apply(corrupt); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("corrupt zlib accepted: %v", err)
	}
	hdr, parts := testWireParts(p)
	parts[0].data = append(bytes.Clone(parts[0].data), 0)
	trailing := testWireBuild(hdr, parts)
	if _, err := d.Apply(trailing); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("trailing compressed data accepted: %v", err)
	}
	if seq, ok := d.Sequence(); !ok || seq != 1 || !bytes.Equal(old.Buffer.Pix, a.Pix) {
		t.Fatal("failed gradient changed baseline")
	}
	applyFrameFixture(t, &d, p, delta, 2)
	// One nonopaque pixel in a large rectangle is enough to forbid RGB mode.
	alpha := textureFrame(2)
	alpha.Row(157, 331, 1)[3] = 254
	p = encodeFrameFixture(t, e, frameCodecPixels(alpha, 3, 0, nil), 0)
	if testWireMode(p, 0) == frameGradient {
		t.Fatal("lossy alpha discard")
	}
	applyFrameFixture(t, &d, p, alpha, 3)
	// Noise/palette sprites continue ordinary raw/zlib paths.
	for k, f := range []*frame.Buffer{frameCodecFixture(t, 640, 360, 55), frameCodecPatch(alpha, alpha.Bounds(), 5)} {
		p = encodeFrameFixture(t, e, frameCodecPixels(f, uint64(k+4), 0, nil), 0)
		if testWireMode(p, 0) == frameGradient {
			t.Fatal("inefficient scene selected gradient")
		}
		applyFrameFixture(t, &d, p, f, uint64(k+4))
	}
}
func TestSessionGradientNegotiatesAndOptsOut(t *testing.T) {
	for _, v := range []struct {
		name           string
		client, server bool
		want           bool
	}{{"both", false, false, true}, {"client-disabled", true, false, false}, {"server-disabled", false, true, false}} {
		t.Run(v.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a := textureFrame(0)
			src, _ := memory.New(a)
			defer src.Close()
			l, r := net.Pipe()
			defer l.Close()
			defer r.Close()
			done := make(chan error, 1)
			go func() {
				done <- NewServer(src, ServerConfig{TrustedStream: true, DisableFrameGradient: v.server}).ServeConn(ctx, fragmentedConn{l})
			}()
			c, e := Connect(ctx, fragmentedConn{r}, ClientConfig{TrustedStream: true, Requested: FeatureFrames, DisableFrameGradient: v.client})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			if c.Features().Has(FeatureFrameGradient) != v.want {
				t.Fatal("incorrect negotiated gradient capability")
			}
			p, e := c.call(ctx, FeatureFrames, getFrame, nil)
			if e != nil {
				t.Fatal(e)
			}
			_, rest, ok := readExactFrameHeader(p[:len(p)-frameChecksumSize])
			if !ok {
				t.Fatal("wire header")
			}
			_, mode, _, _, ok := readExactRectHeader(rest)
			if !ok || (mode == frameGradient) != v.want {
				t.Fatalf("unexpected actual wire mode %d", mode)
			}
			f, e := c.decoder.Apply(p)
			if e != nil || !bytes.Equal(f.Buffer.Pix, a.Pix) {
				t.Fatal("actual wire decode failed", e)
			}
			c.Close()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("server did not stop")
			}
		})
	}
}
func BenchmarkSessionTextureGradient(b *testing.B) {
	fs := make([]*frame.Buffer, 30)
	for i := range fs {
		fs[i] = textureFrame(i)
	}
	for _, green := range []bool{false, true} {
		b.Run(fmt.Sprintf("gradient=%t", green), func(b *testing.B) {
			e := FrameEncoder{EnableGradient: green}
			var n int64
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				f := fs[i%len(fs)]
				p, err := e.Encode(frame.AsPixelFrame(frame.Frame{Buffer: f, Sequence: uint64(i + 1)}), 0)
				if err != nil {
					b.Fatal(err)
				}
				n += int64(len(p))
			}
			b.ReportMetric(float64(n)/float64(b.N), "wire-B/op")
		})
	}
}

func TestConservativeDesktopDamageRefinement(t *testing.T) {
	const w, h = 1920, 1080
	a, _ := frame.New(w, h, 0)
	for i := 3; i < len(a.Pix); i += 4 {
		a.Pix[i] = 255
	}
	b := a.Clone()
	r := image.Rect(123, 225, 763, 585)
	tex := textureFrame(2)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(b.Row(y, r.Min.X, r.Dx()), tex.Row(y-r.Min.Y, 0, r.Dx()))
	}
	enc := FrameEncoder{EnableGradient: true}
	dec := FrameDecoder{EnableGradient: true}
	old := encodeFrameFixture(t, enc, frameCodecPixels(a, 1, 0, nil), 0)
	applyFrameFixture(t, &dec, old, a, 1)
	broad := encodeFrameFixture(t, FrameEncoder{}, frameCodecPixels(b, 2, 1, []image.Rectangle{b.Bounds()}), 1)
	refined := frame.DiffRects(a, b, []image.Rectangle{b.Bounds()}, maxFrameRects)
	p := encodeFrameFixture(t, enc, frameCodecPixels(b, 2, 1, refined), 1)
	applyFrameFixture(t, &dec, p, b, 2)
	if len(p) > 20000 || len(p) > len(broad)/10 {
		t.Fatalf("unrefined=%d refined=%d rects=%v", len(broad), len(p), refined)
	}
	t.Logf("1920×1080 conservative full hint %d B -> %d B, exact", len(broad), len(p))
}

func TestNegotiatedFullTileCover(t *testing.T) {
	a, _ := frame.New(1920, 1080, 0)
	for i := 3; i < len(a.Pix); i += 4 {
		a.Pix[i] = 255
	}
	tex := textureFrame(3)
	for y := 0; y < tex.Height; y++ {
		copy(a.Row(y+193, 117, tex.Width), tex.Row(y, 0, tex.Width))
	}
	enc := FrameEncoder{EnableGradient: true}
	p := encodeFrameFixture(t, enc, frameCodecPixels(a, 1, 0, nil), 0)
	var old FrameDecoder
	if _, err := old.Apply(p); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("unnegotiated full tiles: %v", err)
	}
	dec := FrameDecoder{EnableGradient: true}
	applyFrameFixture(t, &dec, p, a, 1)
	if testWireCount(p) <= 1 {
		t.Fatal("untiled")
	}
	// Move the second rectangle onto the first: same area, invalid cover.
	hdr, parts := testWireParts(p)
	parts[1].r = parts[1].r.Sub(parts[1].r.Min).Add(parts[0].r.Min)
	broken := testWireBuild(hdr, parts)
	var reject = FrameDecoder{EnableGradient: true}
	if _, err := reject.Apply(broken); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("overlapping full tile accepted: %v", err)
	}
	t.Logf("full 1080p image %d B in %d tiles", len(p), testWireCount(p))
}
