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
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

type fragmentedSessionConn struct{ net.Conn }

func (c fragmentedSessionConn) Write(p []byte) (int, error) { return c.Conn.Write(p[:min(37, len(p))]) }

func TestOwnedXRandRDirectSessionMode(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_XRANDR_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly owned native multi-mode Xorg fixture")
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
	eng, e := engine.Open(ctx, p, desktop.Spec{})
	check(e)
	defer eng.Close()
	view := eng.Attach(false)
	defer view.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- session.NewServer(view, session.ServerConfig{TrustedStream: true, AllowDisplayManagement: true, Displays: eng}).ServeConn(ctx, fragmentedSessionConn{a})
	}()
	c, e := session.Connect(ctx, fragmentedSessionConn{b}, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames | session.FeatureDisplays | session.FeatureDisplayManagement})
	check(e)
	defer c.Close()
	if !c.Features().Has(session.FeatureFrames | session.FeatureDisplays | session.FeatureDisplayManagement) {
		t.Fatal("direct display management not negotiated")
	}
	old, next := image.Pt(800, 600), image.Pt(640, 480)
	first, e := c.NextFrame(ctx)
	check(e)
	if first.Buffer.Bounds().Size() != old {
		t.Fatal("wrong fixture initial size")
	}
	ds, e := c.ListDisplays(ctx)
	check(e)
	if len(ds) != 1 || ds[0].PixelSize != old {
		t.Fatalf("wrong native inventory %+v", ds)
	}
	id := ds[0].ID
	modes, e := c.DisplayModes(ctx, id)
	check(e)
	before, target := "", ""
	for _, m := range modes {
		if m.Current && m.PixelSize == old {
			before = m.ID
		}
		if m.PixelSize == next {
			target = m.ID
		}
	}
	if before == "" || target == "" {
		t.Fatal("fixture exact native mode unavailable")
	}
	if e = c.SetDisplayMode(ctx, id, "invalid-mode"); e == nil {
		t.Fatal("invalid mode accepted")
	}
	// Pending frame demand on a static desk must not block display controls
	// on the same direct 37-byte fragmented session.
	type result struct {
		f frame.Frame
		e error
	}
	wait := make(chan result, 1)
	go func() { f, e := c.NextFrame(ctx); wait <- result{f, e} }()
	check(c.SetDisplayMode(ctx, id, target))
	var resized frame.Frame
	select {
	case r := <-wait:
		check(r.e)
		resized = r.f
	case <-ctx.Done():
		t.Fatal("direct pending frame stalled")
	}
	for resized.Buffer.Bounds().Size() != next {
		resized, e = c.NextFrame(ctx)
		check(e)
	}
	modes, e = c.DisplayModes(ctx, id)
	check(e)
	confirmed := false
	for _, m := range modes {
		if m.Current && m.ID == target && m.PixelSize == next {
			confirmed = true
		}
	}
	if !confirmed {
		t.Fatal("native mode not actually changed")
	}
	// Paint actual native content at the new resolution.
	x, e := xgb.NewConnDisplay(display)
	check(e)
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	check(xproto.ChangeWindowAttributesChecked(x, root, xproto.CwBackPixel, []uint32{0x415b27}).Check())
	check(xproto.ClearAreaChecked(x, false, root, 0, 0, 0, 0).Check())
	font, e := xproto.NewFontId(x)
	check(e)
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	gc, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(root), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xffffff, 0x415b27, uint32(font)}).Check())
	for i, line := range []string{"GO-DESKTOP / DIRECT SESSION DISPLAY", "Non-RFB native display management", "Actual XRandR mode 800x600 -> 640x480", "Live frame and control share fragmented peer", "No capture restart or VNC layer"} {
		check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(root), gc, 24, int16(44+i*24), line).Check())
	}
	for {
		resized, e = c.NextFrame(ctx)
		check(e)
		if resized.Buffer.Bounds().Size() != next {
			continue
		}
		q := resized.Buffer.Row(10, 10, 1)
		textVisible := false
		for yy := 32; yy < 56 && !textVisible; yy++ {
			for xx := 20; xx < 300; xx++ {
				v := resized.Buffer.Row(yy, xx, 1)
				if v[0] == 255 && v[1] == 255 && v[2] == 255 {
					textVisible = true
					break
				}
			}
		}
		if q[0] == 0x27 && q[1] == 0x5b && q[2] == 0x41 && textVisible {
			break
		}
	}
	if path := os.Getenv("GO_DESKTOP_TEST_DIRECT_RESIZE_PNG"); path != "" {
		im := image.NewNRGBA(resized.Buffer.Bounds())
		for y := 0; y < resized.Buffer.Height; y++ {
			for x := 0; x < resized.Buffer.Width; x++ {
				q := resized.Buffer.Row(y, x, 1)
				i := y*im.Stride + x*4
				im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = q[2], q[1], q[0], 255
			}
		}
		f, e := os.Create(path)
		check(e)
		check(png.Encode(f, im))
		check(f.Close())
	}
	// Same direct peer restores the mode and receives native original size.
	check(c.SetDisplayMode(ctx, id, before))
	for {
		f, e := c.NextFrame(ctx)
		check(e)
		if f.Buffer.Bounds().Size() == old {
			break
		}
	}
	t.Log("PASS direct non-RFB Session real XRandR mode 800x600 -> 640x480 -> 800x600; pending frame and native display control on same 37-byte fragmented peer")
	_ = c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("direct peer did not close")
	}
}
