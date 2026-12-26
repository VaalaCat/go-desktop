package session

import (
	"bytes"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"image"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestFrameCopyScrollExact(t *testing.T) {
	const w, h = 640, 480
	a, _ := frame.New(w, h, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := a.Row(y, x, 1)
			p[0] = byte(x ^ y)
			p[1] = byte(y * 3)
			p[2] = byte(x/3 + y/7)
			p[3] = 255
		}
	}
	b := a.Clone()
	r := image.Rect(16, 16, 624, 464)
	for y := r.Min.Y; y < r.Max.Y-16; y++ {
		copy(b.Row(y, r.Min.X, r.Dx()), a.Row(y+16, r.Min.X, r.Dx()))
	}
	for y := r.Max.Y - 16; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			p := b.Row(y, x, 1)
			p[0] = 255
			p[1] = 80
			p[2] = 20
			p[3] = 255
		}
	}
	fa := frameCodecPixels(a, 1, 0, nil)
	fb := frameCodecPixels(b, 2, 1, []image.Rectangle{r})
	var stats FrameEncodeStats
	e := FrameEncoder{EnableGradient: true, EnableCopy: true, OnStats: func(s FrameEncodeStats) { stats = s }}
	d := FrameDecoder{EnableGradient: true, EnableCopy: true}
	old := applyFrameFixture(t, &d, encodeFrameFixture(t, e, fa, 0), a, 1)
	without := encodeFrameFixture(t, e, fb, 1)
	payload, err := e.EncodeAgainst(fb, fa)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Rects[0].Mode != "copy" || len(payload) > len(without)/4 {
		t.Fatalf("copy not beneficial: old=%d new=%d stats=%+v", len(without), len(payload), stats)
	}
	if stats.PayloadBytes != len(payload) {
		t.Fatal("stats length mismatch")
	}
	// Sources outside the baseline must reject before commit.
	hdr, parts := testWireParts(payload)
	parts[0].data = appendMoveCoordinates(nil, parts[0].r, image.Pt(65535, 0))
	broken := testWireBuild(hdr, parts)
	if _, err := d.Apply(broken); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("invalid source accepted: %v", err)
	}
	if seq, _ := d.Sequence(); seq != 1 {
		t.Fatal("corrupt update committed")
	}
	disabled := FrameDecoder{EnableGradient: true}
	applyFrameFixture(t, &disabled, encodeFrameFixture(t, e, fa, 0), a, 1)
	if _, err := disabled.Apply(payload); !errors.Is(err, ErrFramePayload) {
		t.Fatalf("unnegotiated copy accepted: %v", err)
	}
	applyFrameFixture(t, &d, payload, b, 2)
	if !bytes.Equal(old.Buffer.Pix, a.Pix) {
		t.Fatal("old immutable snapshot overwritten")
	}
	t.Logf("scroll exact: no copy %d B -> %d B", len(without), len(payload))
}

func TestThinTextureGradientSampling(t *testing.T) {
	a := textureFrame(0)
	e := FrameEncoder{EnableGradient: true}
	r := image.Rect(32, 0, 640, 32)
	p := encodeFrameFixture(t, e, frameCodecPixels(a, 2, 1, []image.Rectangle{r}), 1)
	if testWireMode(p, 0) != frameGradient || len(p) > 4000 {
		t.Fatalf("thin texture encoded mode=%d bytes=%d", testWireMode(p, 0), len(p))
	}
}

func TestFillPreservesAllChannelsAndNegotiation(t *testing.T) {
	a, _ := frame.New(90, 80, 0)
	for i := 0; i < len(a.Pix); i += 4 {
		copy(a.Pix[i:i+4], []byte{13, 59, 72, 173})
	}
	e := FrameEncoder{EnableFill: true}
	d := FrameDecoder{EnableFill: true}
	p := encodeFrameFixture(t, e, frameCodecPixels(a, 1, 0, nil), 0)
	if testWireMode(p, 0) != frameFill || len(testWireRect(p, 0).data) != 4 || len(p) > 24 {
		t.Fatalf("fill %d %d", testWireMode(p, 0), len(p))
	}
	applyFrameFixture(t, &d, p, a, 1)
	var disabled FrameDecoder
	if _, err := disabled.Apply(p); !errors.Is(err, ErrFramePayload) {
		t.Fatal("unnegotiated fill accepted", err)
	}
	b := a.Clone()
	b.Row(40, 45, 1)[2]++
	p = encodeFrameFixture(t, e, frameCodecPixels(b, 2, 0, nil), 0)
	if testWireMode(p, 0) == frameFill {
		t.Fatal("non-solid accepted")
	}
	applyFrameFixture(t, &d, p, b, 2)
}

func TestSessionCopyFillNegotiatedOptOut(t *testing.T) {
	for _, v := range []struct {
		client, server bool
		want           bool
	}{{false, false, true}, {true, false, false}, {false, true, false}} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		a := textureFrame(1)
		src, _ := memory.New(a)
		c1, c2 := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- NewServer(src, ServerConfig{TrustedStream: true, DisableFrameCopy: v.server, DisableFrameFill: v.server}).ServeConn(ctx, c1)
		}()
		c, e := Connect(ctx, c2, ClientConfig{TrustedStream: true, DisableFrameCopy: v.client, DisableFrameFill: v.client})
		if e != nil {
			cancel()
			src.Close()
			t.Fatal(e)
		}
		if c.Features().Has(FeatureFrameCopy) != v.want || c.Features().Has(FeatureFrameFill) != v.want {
			t.Fatal("wrong copy/fill intersection")
		}
		f, e := c.NextFrame(ctx)
		if e != nil || !bytes.Equal(f.Buffer.Pix, a.Pix) {
			t.Fatal("exact fallback", e)
		}
		c.Close()
		cancel()
		src.Close()
		<-done
	}
}

func FuzzFrameExtensionsAtomic(f *testing.F) {
	a, _ := frame.New(128, 128, 0)
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			row := a.Row(y, x, 1)
			row[0] = byte(x ^ y)
			row[1] = byte(y * 3)
			row[2] = byte(x/2 + y)
			row[3] = 255
		}
	}
	b := a.Clone()
	r := image.Rect(0, 0, 128, 112)
	for y := 0; y < 112; y++ {
		copy(b.Row(y, 0, 128), a.Row(y+16, 0, 128))
	}
	e := FrameEncoder{EnableGradient: true, EnableCopy: true, EnableFill: true}
	fa := frameCodecPixels(a, 1, 0, nil)
	base, _ := e.Encode(fa, 0)
	delta, _ := e.EncodeAgainst(frameCodecPixels(b, 2, 1, []image.Rectangle{r}), fa)
	fill, _ := frame.New(128, 128, 0)
	whole, _ := e.Encode(frameCodecPixels(fill, 2, 0, nil), 0)
	f.Add(delta)
	f.Add(whole)
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, p []byte) {
		if len(p) > 1<<20 {
			return
		}
		d := FrameDecoder{MaxPixels: 128 * 128, MaxPayload: 1 << 20, EnableGradient: true, EnableCopy: true, EnableFill: true}
		old, err := d.Apply(base)
		if err != nil {
			t.Fatal(err)
		}
		p = bytes.Clone(p)
		if len(p) >= 4 {
			reFrameCRC(p)
		}
		v, err := d.Apply(p)
		if err != nil {
			if seq, _ := d.Sequence(); seq != 1 {
				t.Fatal("invalid update changed sequence")
			}
		} else if v.Buffer == nil || v.Buffer.Validate(128*128) != nil {
			t.Fatal("invalid accepted frame")
		}
		if !bytes.Equal(old.Buffer.Pix, a.Pix) {
			t.Fatal("old baseline overwritten")
		}
	})
}
