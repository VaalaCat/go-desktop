//go:build linux && !android

package x11_test

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func TestOwnedX11IndependentCursor(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly owned X11 fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	root := xproto.Setup(x).DefaultScreen(x)
	// Draw the actual fixture surface on the X server for the evidence PNG.
	// This is not a synthetic framebuffer or post-generated illustration.
	check(xproto.ChangeWindowAttributesChecked(x, root.Root, xproto.CwBackPixel, []uint32{0x1f3040}).Check())
	check(xproto.ClearAreaChecked(x, false, root.Root, 0, 0, 0, 0).Check())
	font, e := xproto.NewFontId(x)
	check(e)
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	labelGC, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, labelGC, xproto.Drawable(root.Root), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xffffff, 0x1f3040, uint32(font)}).Check())
	for i, line := range []string{"GO-DESKTOP / NATIVE X11 CURSOR", "Actual root window via XGB/XDamage + RFB", "Native 12x9 pointer shape and position, separate from framebuffer", "Pointer moved to (240,260), hot spot changed to (4,2)"} {
		check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(root.Root), labelGC, 32, int16(48+i*24), line).Check())
	}
	check(xproto.ChangeGCChecked(x, labelGC, xproto.GcForeground, []uint32{0x476784}).Check())
	check(xproto.PolyFillRectangleChecked(x, xproto.Drawable(root.Root), labelGC, []xproto.Rectangle{{X: 32, Y: 180, Width: 440, Height: 160}}).Check())

	// Exact native cursor fixture: a 12x9 two-color cursor with one
	// transparent row and known nonzero hotspot. X server constructs shape.
	pix, e := xproto.NewPixmapId(x)
	check(e)
	mask, e := xproto.NewPixmapId(x)
	check(e)
	check(xproto.CreatePixmapChecked(x, 1, pix, xproto.Drawable(root.Root), 12, 9).Check())
	check(xproto.CreatePixmapChecked(x, 1, mask, xproto.Drawable(root.Root), 12, 9).Check())
	gc, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(pix), xproto.GcForeground, []uint32{0}).Check())
	fill := func(draw xproto.Pixmap, v uint32, r xproto.Rectangle) {
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground, []uint32{v}).Check())
		check(xproto.PolyFillRectangleChecked(x, xproto.Drawable(draw), gc, []xproto.Rectangle{r}).Check())
	}
	fill(pix, 0, xproto.Rectangle{Width: 12, Height: 9})
	fill(mask, 0, xproto.Rectangle{Width: 12, Height: 9})
	fill(pix, 1, xproto.Rectangle{Width: 6, Height: 9})
	fill(mask, 1, xproto.Rectangle{Width: 12, Height: 8})
	create := func(hx, hy uint16, red, green uint16) xproto.Cursor {
		cur, e := xproto.NewCursorId(x)
		check(e)
		check(xproto.CreateCursorChecked(x, cur, pix, mask, red, green, 0, 0, 0, 65535, hx, hy).Check())
		return cur
	}
	cur := create(2, 3, 65535, 0)
	setCursor := func(c xproto.Cursor) {
		check(xproto.ChangeWindowAttributesChecked(x, root.Root, xproto.CwCursor, []uint32{uint32(c)}).Check())
	}
	setCursor(cur)
	warp := func(p image.Point) {
		check(xproto.WarpPointerChecked(x, 0, root.Root, 0, 0, 0, 0, int16(p.X), int16(p.Y)).Check())
	}
	firstPos := image.Pt(100, 120)
	warp(firstPos)
	p := x11.NewProvider(x11.Options{Display: display})
	caps, e := p.Capabilities(ctx)
	check(e)
	if !caps.Cursor {
		t.Fatal("XFixes independent cursor not probed")
	}
	d, e := engine.Open(ctx, p, desktop.Spec{})
	check(e)
	defer d.Close()
	// Verify the native SDK through the long-lived engine. Rendering the
	// shape is deliberately a separate surface from the desktop pixels.
	native, _, e := d.CursorSnapshot(ctx)
	check(e)
	if native.Hotspot != image.Pt(2, 3) || native.Position != firstPos || native.Shape.Bounds().Size() != image.Pt(12, 9) || !native.Visible {
		t.Fatalf("native cursor metadata = %+v", native)
	}
	if native.Shape.NRGBAAt(0, 0) != (color.NRGBA{R: 255, A: 255}) || native.Shape.NRGBAAt(11, 0) != (color.NRGBA{B: 255, A: 255}) || native.Shape.NRGBAAt(0, 8).A != 0 {
		t.Fatalf("native cursor shape mismatch: %v, %v, %v", native.Shape.NRGBAAt(0, 0), native.Shape.NRGBAAt(11, 0), native.Shape.NRGBAAt(0, 8))
	}
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- rfb.NewServer(d, rfb.ServerConfig{AllowNone: true}).ServeConn(ctx, a) }()
	c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true, EnableCursor: true})
	check(e)
	defer c.Close()
	r := image.Rect(0, 0, int(root.WidthInPixels), int(root.HeightInPixels))
	check(c.Request(r, false))
	before, e := c.ReadUpdate()
	check(e)
	initial, ok := c.Cursor()
	if !ok || initial.Position != firstPos || initial.Hotspot != native.Hotspot || initial.Shape.NRGBAAt(0, 0) != native.Shape.NRGBAAt(0, 0) {
		t.Fatalf("initial RichCursor/PointerPos mismatch: %+v", initial)
	}
	pixels := before.Buffer.Clone()
	// A local native warp causes only a negotiated pointer-position update.
	// It must wake an outstanding incremental request despite no new frame.
	nextPos := image.Pt(240, 260)
	check(c.Request(r, true))
	warp(nextPos)
	moved, e := c.ReadUpdate()
	check(e)
	next, ok := c.Cursor()
	if !ok || next.Position != nextPos || next.Shape != initial.Shape || len(moved.Damage) != 0 {
		t.Fatalf("motion repainted pixels or replaced shape: cursor=%+v damage=%v", next, moved.Damage)
	}
	for i, v := range pixels.Pix {
		if moved.Buffer.Pix[i] != v {
			t.Fatal("native pointer burned into framebuffer")
		}
	}
	// XFixes shape-change event wakes the session without mouse movement.
	secondCursor := create(4, 2, 0, 65535)
	check(c.Request(r, true))
	setCursor(secondCursor)
	shapeUpdate, e := c.ReadUpdate()
	check(e)
	changed, _ := c.Cursor()
	if changed.Shape == initial.Shape || changed.Hotspot != image.Pt(4, 2) || changed.Position != nextPos || changed.Shape.NRGBAAt(0, 0) != (color.NRGBA{G: 255, A: 255}) || len(shapeUpdate.Damage) != 0 {
		t.Fatalf("shape update mismatch: cursor=%+v damage=%v", changed, shapeUpdate.Damage)
	}
	if fn := os.Getenv("GO_DESKTOP_X11_CURSOR_SCREENSHOT"); fn != "" {
		// Capture actual native cursor pixels and actual RFB screen pixels,
		// composed by the SDK consumer; the framebuffer remains cursor-free.
		im := image.NewNRGBA(r)
		for yy := 0; yy < r.Dy(); yy++ {
			for xx := 0; xx < r.Dx(); xx++ {
				p := shapeUpdate.Buffer.Row(yy, xx, 1)
				im.SetNRGBA(xx, yy, color.NRGBA{R: p[2], G: p[1], B: p[0], A: 255})
			}
		}
		at := changed.Position.Sub(changed.Hotspot)
		for yy := 0; yy < changed.Shape.Bounds().Dy(); yy++ {
			for xx := 0; xx < changed.Shape.Bounds().Dx(); xx++ {
				p := changed.Shape.NRGBAAt(xx, yy)
				if p.A != 0 {
					im.SetNRGBA(at.X+xx, at.Y+yy, p)
				}
			}
		}
		f, e := os.Create(fn)
		check(e)
		check(png.Encode(f, im))
		check(f.Close())
	}
	t.Logf("PASS native XFixes shape 12x9 hotspot (2,3), actual local movement %v -> %v, native replacement hotspot %v; both incremental cursor-only updates have 0 framebuffer rectangles", firstPos, nextPos, changed.Hotspot)
	_ = c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("RFB server shutdown")
	}
}
