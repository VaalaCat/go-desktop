//go:build linux && !android

package x11_test

import (
	"context"
	"image"
	"image/png"
	"net"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// This test changes only the authenticated, test-owned dummy Xorg server.
func TestOwnedXRandRRFBSetDesktopSize(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_XRANDR_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly owned multi-mode native Xorg fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	p := x11.NewProvider(x11.Options{Display: display, AllowResize: true, TrustDamage: true})
	displays, e := p.ListDisplays(ctx)
	check(e)
	if len(displays) != 1 || displays[0].PixelSize != image.Pt(800, 600) {
		t.Fatalf("wrong fixture %+v", displays)
	}
	id := displays[0].ID
	session, e := engine.Open(ctx, p, desktop.Spec{DisplayID: id})
	check(e)
	defer session.Close()
	view := session.Attach(true)
	defer view.Close()
	server := rfb.NewServer(view, rfb.ServerConfig{AllowNone: true, ReadOnly: true, AllowResize: true})
	connect := func() *rfb.Client {
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- server.ServeConn(ctx, a) }()
		c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true, EnableExtendedDesktopSize: true})
		check(e)
		t.Cleanup(func() {
			_ = c.Close()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("RFB server failed to close")
			}
		})
		return c
	}
	c, observer := connect(), connect()
	old, next := image.Pt(800, 600), image.Pt(640, 480)
	initial := func(c *rfb.Client) {
		check(c.Request(image.Rectangle{Max: old}, false))
		u, e := c.ReadUpdate()
		check(e)
		ev, ok := c.LastDesktopSizeEvent()
		if !ok || ev.Layout.Size != old || ev.Reason != rfb.DesktopSizeServer || u.Resized || len(u.Damage) != 0 {
			t.Fatalf("invalid EDS handshake %+v %+v", ev, u)
		}
		u, e = c.ReadUpdate()
		check(e)
		if len(u.Damage) == 0 || u.Buffer.Bounds().Size() != old {
			t.Fatal("native full frame absent")
		}
	}
	initial(c)
	initial(observer)
	check(c.ResizeDesktop(next))
	u, e := c.ReadUpdate()
	check(e)
	ev, _ := c.LastDesktopSizeEvent()
	if !u.Resized || ev.Reason != rfb.DesktopSizeRequested || ev.Status != rfb.DesktopSizeSuccess || ev.Layout.Size != next {
		t.Fatalf("SetDesktopSize failed %+v", ev)
	}
	observed, e := observer.ReadUpdate()
	check(e)
	ev, _ = observer.LastDesktopSizeEvent()
	if !observed.Resized || ev.Reason != rfb.DesktopSizeOtherClient || ev.Layout.Size != next {
		t.Fatalf("second viewer did not receive reason 2 %+v", ev)
	}
	modes, e := session.DisplayModes(ctx, id)
	check(e)
	found := false
	for _, m := range modes {
		if m.Current && m.PixelSize == next {
			found = true
		}
	}
	if !found {
		t.Fatal("actual native XRandR mode did not change")
	}
	// Draw in the now genuinely resized X server; capture actual pixel data.
	x, e := xgb.NewConnDisplay(display)
	check(e)
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	check(xproto.ChangeWindowAttributesChecked(x, root, xproto.CwBackPixel, []uint32{0x1d5d70}).Check())
	check(xproto.ClearAreaChecked(x, false, root, 0, 0, 0, 0).Check())
	font, e := xproto.NewFontId(x)
	check(e)
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	gc, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(root), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xffffff, 0x1d5d70, uint32(font)}).Check())
	for i, line := range []string{"GO-DESKTOP / STANDARD RFB RESIZE", "ExtendedDesktopSize -308 / SetDesktopSize 251", "Native XRandR 800x600 -> 640x480", "Requester status success; second viewer notified", "One live connection; no capture restart"} {
		check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(root), gc, 24, int16(44+i*24), line).Check())
	}
	// EDS is followed by incremental requests, never recursive full EDS.
	for {
		check(c.Request(image.Rectangle{Max: next}, true))
		u, e = c.ReadUpdate()
		check(e)
		if u.Buffer.Bounds().Size() != next {
			t.Fatal("wrong resized frame")
		}
		pix := u.Buffer.Row(10, 10, 1)
		inText := false
		for yy := 32; yy < 56 && !inText; yy++ {
			for xx := 20; xx < 300; xx++ {
				q := u.Buffer.Row(yy, xx, 1)
				if q[0] == 255 && q[1] == 255 && q[2] == 255 {
					inText = true
					break
				}
			}
		}
		if pix[0] == 0x70 && pix[1] == 0x5d && pix[2] == 0x1d && inText {
			break
		}
	}
	if path := os.Getenv("GO_DESKTOP_TEST_RFB_RESIZE_PNG"); path != "" {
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
	// Invalid native size is explicitly rejected, without layout adjustment.
	check(c.ResizeDesktop(image.Pt(777, 555)))
	u, e = c.ReadUpdate()
	check(e)
	ev, _ = c.LastDesktopSizeEvent()
	if u.Resized || ev.Status != rfb.DesktopSizeInvalidLayout {
		t.Fatalf("unsupported native size accepted %+v", ev)
	}
	check(c.ResizeDesktop(old))
	u, e = c.ReadUpdate()
	check(e)
	ev, _ = c.LastDesktopSizeEvent()
	if !u.Resized || ev.Status != rfb.DesktopSizeSuccess || ev.Layout.Size != old {
		t.Fatalf("restore failed %+v", ev)
	}
	observed, e = observer.ReadUpdate()
	check(e)
	ev, _ = observer.LastDesktopSizeEvent()
	if !observed.Resized || ev.Reason != rfb.DesktopSizeOtherClient || ev.Layout.Size != old {
		t.Fatal("observer restore not notified")
	}
	t.Log("PASS standard RFB ExtendedDesktopSize -308 + SetDesktopSize 251 -> real XRandR mode 800x600 -> 640x480 -> 800x600; reason 1/2, invalid mode status 3, same live engine/RFB sessions")
}
