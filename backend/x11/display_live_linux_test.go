//go:build linux && !android

package x11_test

import (
	"context"
	"errors"
	"image"
	"image/png"
	"net"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestOwnedXRandRModeSwitch(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_XRANDR_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly owned native multi-mode Xorg fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	p := x11.NewProvider(x11.Options{Display: display, AllowResize: true, TrustDamage: true})
	caps, e := p.Capabilities(ctx)
	check(e)
	if !caps.Resize {
		t.Fatal("no native resize capability")
	}
	displays, e := p.ListDisplays(ctx)
	check(e)
	if len(displays) != 1 {
		t.Fatal(displays)
	}
	id := displays[0].ID
	modes, e := p.DisplayModes(ctx, id)
	check(e)
	var from, target desktop.DisplayMode
	for _, m := range modes {
		if m.Current {
			from = m
		}
		if m.PixelSize == image.Pt(640, 480) {
			target = m
		}
	}
	if from.ID == "" || from.PixelSize != image.Pt(800, 600) || target.ID == "" {
		t.Fatalf("fixture modes %+v", modes)
	}
	disabled := x11.NewProvider(x11.Options{Display: display})
	if e := disabled.SetDisplayMode(ctx, id, target.ID); !errors.Is(e, desktop.ErrUnsupportedDisplayMode) {
		t.Fatalf("resize not opt-in: %v", e)
	}
	if e := p.SetDisplayMode(ctx, id, "invalid"); !errors.Is(e, desktop.ErrDisplayModeUnavailable) {
		t.Fatalf("invalid mode accepted: %v", e)
	}
	d, e := p.Open(ctx, desktop.Spec{DisplayID: id})
	check(e)
	defer d.Close()
	watch := desktop.WatchDisplays(ctx, p, 250*time.Millisecond)
	initial := <-watch
	if initial.Err != nil || len(initial.Displays) != 1 || initial.Displays[0].PixelSize != from.PixelSize {
		t.Fatal(initial)
	}
	server, client := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- rfb.NewServer(d, rfb.ServerConfig{AllowNone: true}).ServeConn(ctx, server) }()
	c, e := rfb.Connect(ctx, client, rfb.ClientConfig{AllowNone: true})
	check(e)
	defer c.Close()
	check(c.Request(image.Rectangle{Max: from.PixelSize}, false))
	before, e := c.ReadUpdate()
	check(e)
	if before.Buffer.Bounds().Size() != from.PixelSize {
		t.Fatal(before.Buffer.Bounds())
	}
	check(c.Request(before.Buffer.Bounds(), true))
	resizer, ok := d.(desktop.Resizer)
	if !ok {
		t.Fatal("missing live Resizer")
	}
	check(resizer.Resize(ctx, target.PixelSize))
	u, e := c.ReadUpdate()
	check(e)
	if !u.Resized || u.Buffer.Bounds().Size() != target.PixelSize {
		t.Fatalf("RFB size update missing: %+v", u)
	}
	check(c.Request(u.Buffer.Bounds(), false))
	u, e = c.ReadUpdate()
	check(e)
	if u.Buffer.Bounds().Size() != target.PixelSize {
		t.Fatal("wrong resized frame")
	}
	select {
	case change := <-watch:
		if change.Err != nil || change.Displays[0].PixelSize != target.PixelSize {
			t.Fatal(change)
		}
	case <-ctx.Done():
		t.Fatal("inventory change not delivered")
	}
	modes, e = p.DisplayModes(ctx, id)
	check(e)
	found := false
	for _, m := range modes {
		if m.Current && m.ID == target.ID && m.PixelSize == target.PixelSize {
			found = true
		}
	}
	if !found {
		t.Fatal("native current mode not confirmed")
	}
	// Paint after native resize and request real RFB pixels, not fake output.
	x, e := xgb.NewConnDisplay(display)
	check(e)
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	check(xproto.ChangeWindowAttributesChecked(x, root, xproto.CwBackPixel, []uint32{0x135063}).Check())
	check(xproto.ClearAreaChecked(x, false, root, 0, 0, 0, 0).Check())
	font, e := xproto.NewFontId(x)
	check(e)
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	gc, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(root), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xffffff, 0x135063, uint32(font)}).Check())
	for i, line := range []string{"GO-DESKTOP / REAL XRANDR MODE CHANGE", "Native dummy Xorg: 800x600 -> 640x480", "RFB session remained connected and resized", "Actual captured pixels after mode change"} {
		check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(root), gc, 32, int16(50+i*24), line).Check())
	}
	for {
		check(c.Request(image.Rectangle{Max: target.PixelSize}, false))
		u, e = c.ReadUpdate()
		check(e)
		pix := u.Buffer.Row(10, 10, 1)
		inText := false
		for yy := 35; yy < 60 && !inText; yy++ {
			for xx := 30; xx < 300; xx++ {
				p := u.Buffer.Row(yy, xx, 1)
				if p[0] == 255 && p[1] == 255 && p[2] == 255 {
					inText = true
					break
				}
			}
		}
		if pix[0] == 0x63 && pix[1] == 0x50 && pix[2] == 0x13 && inText {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("resized native content did not arrive")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if path := os.Getenv("GO_DESKTOP_TEST_XRANDR_PNG"); path != "" {
		im := image.NewNRGBA(u.Buffer.Bounds())
		for y := 0; y < u.Buffer.Height; y++ {
			for x := 0; x < u.Buffer.Width; x++ {
				p := u.Buffer.Row(y, x, 1)
				i := y*im.Stride + x*4
				im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = p[2], p[1], p[0], 255
			}
		}
		f, e := os.Create(path)
		check(e)
		check(png.Encode(f, im))
		check(f.Close())
	}
	check(c.Request(u.Buffer.Bounds(), true))
	check(p.SetDisplayMode(ctx, id, from.ID))
	// External-to-source native change should wake even with TrustDamage.
	for {
		u, e = c.ReadUpdate()
		check(e)
		if u.Resized {
			break
		}
		// A pending pre-restore paint may satisfy the request first.
		check(c.Request(u.Buffer.Bounds(), true))
	}
	if u.Buffer.Bounds().Size() != from.PixelSize {
		t.Fatalf("external mode restore did not resize: %+v", u)
	}
	t.Logf("PASS actual RandR mode %v -> %v -> %v; native current mode and inventory change verified; RFB persistent DesktopSize updates", from.PixelSize, target.PixelSize, from.PixelSize)
	_ = c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("RFB server shutdown")
	}
}
