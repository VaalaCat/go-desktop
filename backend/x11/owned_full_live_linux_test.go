//go:build linux && !android

package x11

import (
	"bytes"
	"context"
	"image"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestOwnedX11FullScrollBandReuse(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly isolated X11 fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	screen := xproto.Setup(x).DefaultScreen(x)
	const w, h, dy = 800, 600, 16
	if screen.WidthInPixels != w || screen.HeightInPixels != h {
		t.Fatal("requires 800x600 test fixture")
	}
	root := xproto.Drawable(screen.Root)
	gc, e := xproto.NewGcontextId(x)
	if e != nil {
		t.Fatal(e)
	}
	if e = xproto.CreateGCChecked(x, gc, root, xproto.GcForeground, []uint32{0}).Check(); e != nil {
		t.Fatal(e)
	}
	expected, _ := frame.New(w, h, 0)
	paint := func(y0, y1 int, color uint32) {
		xproto.ChangeGC(x, gc, xproto.GcForeground, []uint32{color})
		xproto.PolyFillRectangle(x, root, gc, []xproto.Rectangle{{X: 0, Y: int16(y0), Width: w, Height: uint16(y1 - y0)}})
		for y := y0; y < y1; y++ {
			r := expected.Row(y, 0, w)
			for i := 0; i < len(r); i += 4 {
				r[i], r[i+1], r[i+2], r[i+3] = byte(color), byte(color>>8), byte(color>>16), 255
			}
		}
	}
	for y := 0; y < h; y += dy {
		paint(y, min(y+dy, h), 0x303000+uint32(y*19))
	}
	if _, e = xproto.GetInputFocus(x).Reply(); e != nil {
		t.Fatal(e)
	}
	d, e := NewProvider(Options{Display: display, FPS: 120, TrustDamage: true}).Open(ctx, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	first, _, e := desktop.ReadPixels(ctx, d)
	if e != nil {
		t.Fatal(e)
	}
	before := bytes.Clone(first.Materialize().Buffer.Pix)
	if !bytes.Equal(before, expected.Pix) {
		t.Fatal("initial native pixels differ")
	}
	// Test-owned server only: atomically queue the actual XCopyArea and newly
	// exposed strip so an unrelated capture cannot observe an artificial gap.
	if e = xproto.GrabServerChecked(x).Check(); e != nil {
		t.Fatal(e)
	}
	xproto.CopyArea(x, root, root, gc, 0, dy, 0, 0, w, h-dy)
	for y := 0; y < h-dy; y++ {
		copy(expected.Row(y, 0, w), expected.Row(y+dy, 0, w))
	}
	paint(h-dy, h, 0x123456)
	if e = xproto.UngrabServerChecked(x).Check(); e != nil {
		t.Fatal(e)
	}
	match := func(f frame.PixelFrame) bool {
		if f.Buffer.Bounds() != image.Rect(0, 0, w, h) {
			return false
		}
		for y := 0; y < h; y++ {
			if !bytes.Equal(f.Buffer.Row(y, 0, w), expected.Row(y, 0, w)) {
				return false
			}
		}
		return true
	}
	var f frame.PixelFrame
	for {
		var ch <-chan struct{}
		f, ch, e = desktop.ReadPixels(ctx, d)
		if e != nil {
			t.Fatal(e)
		}
		if f.Sequence > first.Sequence && match(f) {
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("native scroll did not settle exact")
		}
	}
	if !bytes.Equal(first.Materialize().Buffer.Pix, before) {
		t.Fatal("retained old native frame changed")
	}
	shared := 0
	for y := 0; y < h-dy; y += dy {
		a, b := first.Buffer.Row(y+dy, 0, w), f.Buffer.Row(y, 0, w)
		if &a[0] == &b[0] {
			shared++
		}
	}
	if !localUnixDisplay(display) && shared < (h/dy)/2 {
		t.Fatalf("wanted exact native GetImage band reuse, shared=%d", shared)
	}
	t.Logf("actual XCopyArea + native readback exact full frame, immutable prior, aligned old row pointer reuse %d/%d", shared, (h-dy)/dy)
}
