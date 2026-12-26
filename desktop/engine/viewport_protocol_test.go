package engine_test

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

type viewportProvider struct{ d *memory.Desktop }

func (p *viewportProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return p.d, nil
}
func (p *viewportProvider) ListDisplays(context.Context) ([]desktop.Display, error) { return nil, nil }
func (p *viewportProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true}, nil
}
func TestViewportRFBWire(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	src, _ := frame.New(1920, 1080, 0)
	// Owned synthetic desktop with a title strip, sidebar, and a window.
	for y := 0; y < src.Height; y++ {
		for x := 0; x < src.Width; x++ {
			i := y*src.Stride + x*4
			b, g, r := byte(75), byte(51), byte(35)
			switch {
			case y < 85:
				b, g, r = 110, 83, 44
			case x < 280:
				b, g, r = 95, 72, 53
			case x >= 330 && x < 1840 && y >= 140 && y < 980:
				b, g, r = 232, 232, 232
				if y < 240 {
					b, g, r = 210, 190, 138
				}
				if y >= 300 && y < 870 && (y-300)%95 < 22 && x < 1680-(y/95%3)*200 {
					b, g, r = 115, 112, 107
				}
			}
			src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = b, g, r, 255
		}
	}
	d, _ := memory.NewOwned(src)
	eng, e := engine.Open(ctx, &viewportProvider{d: d}, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer eng.Close()
	v, e := eng.AttachViewport(true, image.Pt(320, 240))
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- rfb.NewServer(v, rfb.ServerConfig{AllowNone: true}).ServeConn(ctx, a) }()
	c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { c.Close(); <-done }()
	r := image.Rect(0, 0, 320, 240)
	if e = c.Request(r, false); e != nil {
		t.Fatal(e)
	}
	u, e := c.ReadUpdate()
	if e != nil || u.Buffer.Bounds() != r {
		t.Fatal(u, e)
	}
	want, _, e := desktop.ReadPixels(ctx, v)
	if e != nil || !bytes.Equal(u.Buffer.Pix, want.Buffer.(*frame.Buffer).Pix) {
		t.Fatal("RFB decoding mismatch", e)
	}
	if e = c.SendInput(desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120), Buttons: 1}); e != nil {
		t.Fatal(e)
	}
	select {
	case ev := <-d.Events():
		if ev.Position != image.Pt(963, 543) || ev.Buttons != 1 {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if e = c.SendInput(desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120)}); e != nil {
		t.Fatal(e)
	}
	select {
	case ev := <-d.Events():
		if ev.Buttons != 0 {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Save optional evidence of actual decoded wire pixels, not a mock-up.
	if path := os.Getenv("GO_DESKTOP_VIEWPORT_EVIDENCE"); path != "" {
		img := image.NewNRGBA(r)
		for y := 0; y < r.Dy(); y++ {
			frame.SwapRedBlue(img.Pix[y*img.Stride:(y+1)*img.Stride], u.Buffer.Row(y, 0, r.Dx()), true)
		}
		f, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		e = png.Encode(f, img)
		f.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
}
