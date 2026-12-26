//go:build linux && !android

package x11_test

import (
	"context"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// Two explicitly disposable isolated displays: native source and independent
// stock TigerVNC viewer. Never attach a viewer to an existing user display.
func TestOwnedStockTigerViewer(t *testing.T) {
	display, viewerDisplay := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY"), os.Getenv("GO_DESKTOP_TEST_VIEWER_DISPLAY")
	viewerBin, viewerAuth := os.Getenv("GO_DESKTOP_TEST_TIGER_VIEWER"), os.Getenv("GO_DESKTOP_TEST_VIEWER_AUTH")
	if display == "" || viewerDisplay == "" || display == viewerDisplay || viewerBin == "" || viewerAuth == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("two explicitly owned X displays required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x)
	win, e := xproto.NewWindowId(x)
	if e != nil {
		t.Fatal(e)
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(xproto.CreateWindowChecked(x, root.RootDepth, win, root.Root, 0, 0, 800, 600, 0, xproto.WindowClassInputOutput, root.RootVisual, xproto.CwBackPixel|xproto.CwEventMask, []uint32{0x17476c, xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease}).Check())
	check(xproto.MapWindowChecked(x, win).Check())
	check(xproto.SetInputFocusChecked(x, xproto.InputFocusParent, win, 0).Check())
	font, e := xproto.NewFontId(x)
	check(e)
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	gc, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(win), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xffffff, 0x17476c, uint32(font)}).Check())
	for i, line := range []string{"GO-DESKTOP NATIVE X11 SERVER", "Actual independent stock TigerVNC viewer", "Lossless pixels received over standard RFB/TCP"} {
		check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(win), gc, 40, int16(60+i*24), line).Check())
	}
	d, e := x11.NewProvider(x11.Options{Display: display, AllowInput: true}).Open(ctx, desktop.Spec{})
	check(e)
	defer d.Close()
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	check(e)
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, e := ln.Accept()
		if e == nil {
			e = rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, Name: "go-desktop native X11"}).ServeConn(ctx, conn)
		}
		done <- e
	}()
	addr := strings.Replace(ln.Addr().String(), ":", "::", 1)
	// Provide a dedicated, isolated viewer Xauthority only to this process.
	cmd := exec.CommandContext(ctx, viewerBin, "-SecurityTypes=None", "-Shared=1", "-FullScreen=0", addr)
	cmd.Env = append(os.Environ(), "DISPLAY="+viewerDisplay, "XAUTHORITY="+viewerAuth, "XDG_CONFIG_HOME="+t.TempDir(), "XDG_DATA_HOME="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir(), "HOME="+t.TempDir())
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stderr
	check(cmd.Start())
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	// The runner provides a combined authority file for both isolated
	// display numbers; the provider may open additional connections lazily.
	v, e := x11.NewProvider(x11.Options{Display: viewerDisplay, AllowInput: true, SafetyRefresh: 200 * time.Millisecond}).Open(ctx, desktop.Spec{})
	check(e)
	defer v.Close()
	var imageOut *image.NRGBA
	for {
		f, ch, e := v.Snapshot(ctx)
		check(e)
		if f.Buffer != nil {
			found := false
			for y := 50; y < f.Buffer.Height-50 && !found; y += 10 {
				for xx := 50; xx < f.Buffer.Width-50; xx += 10 {
					p := f.Buffer.Row(y, xx, 1)
					if p[0] == 0x6c && p[1] == 0x47 && p[2] == 0x17 {
						found = true
						break
					}
				}
			}
			if found {
				imageOut = image.NewNRGBA(f.Buffer.Bounds())
				for y := 0; y < f.Buffer.Height; y++ {
					for xx := 0; xx < f.Buffer.Width; xx++ {
						p := f.Buffer.Row(y, xx, 1)
						i := y*imageOut.Stride + xx*4
						imageOut.Pix[i], imageOut.Pix[i+1], imageOut.Pix[i+2], imageOut.Pix[i+3] = p[2], p[1], p[0], 255
					}
				}
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("stock viewer pixel not received")
		case e := <-done:
			t.Fatal("server ended", e)
		case <-ch:
		}
	}
	// Locate the exact native viewport by its distinctive first pixel,
	// then compare all 480,000 pixels against the live source snapshot.
	source, _, e := d.Snapshot(ctx)
	check(e)
	start := image.Pt(-1, -1)
	for y := 0; y < imageOut.Bounds().Dy() && start.X < 0; y++ {
		for xx := 0; xx < imageOut.Bounds().Dx(); xx++ {
			p := imageOut.NRGBAAt(xx, y)
			if p.R == 0x17 && p.G == 0x47 && p.B == 0x6c {
				start = image.Pt(xx, y)
				break
			}
		}
	}
	if start.X < 0 || start.X+source.Buffer.Width > imageOut.Bounds().Dx() || start.Y+source.Buffer.Height > imageOut.Bounds().Dy() {
		t.Fatalf("native viewport not contained at %v", start)
	}
	for y := 0; y < source.Buffer.Height; y++ {
		for xx := 0; xx < source.Buffer.Width; xx++ {
			p := source.Buffer.Row(y, xx, 1)
			got := imageOut.NRGBAAt(start.X+xx, start.Y+y)
			if got.R != p[2] || got.G != p[1] || got.B != p[0] || got.A != 255 {
				t.Fatalf("viewer pixel mismatch at %d,%d got=%v want BGRA=%v", xx, y, got, p)
			}
		}
	}
	if out := os.Getenv("GO_DESKTOP_TEST_TIGER_VIEWER_PNG"); out != "" {
		f, e := os.Create(out)
		check(e)
		check(png.Encode(f, imageOut))
		check(f.Close())
	}
	sink := v.(desktop.InputSink)
	check(sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(400, 300), Buttons: 1}))
	check(sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(400, 300)}))
	// Xvfb has no window manager; explicitly focus the actual viewer
	// top-level child under the pointer, not the remote source.
	vx, e := xgb.NewConnDisplay(viewerDisplay)
	check(e)
	defer vx.Close()
	vr := xproto.Setup(vx).DefaultScreen(vx).Root
	pointer, e := xproto.QueryPointer(vx, vr).Reply()
	check(e)
	if pointer.Child == 0 {
		t.Fatal("viewer window not under pointer")
	}
	check(xproto.SetInputFocusChecked(vx, xproto.InputFocusParent, pointer.Child, 0).Check())
	check(sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}))
	check(sink.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: false}))
	events := make(chan [2]bool, 1)
	go func() {
		var hit [2]bool
		for {
			event, e := x.WaitForEvent()
			if event == nil && e == nil {
				return
			}
			switch event.(type) {
			case xproto.KeyPressEvent:
				hit[0] = true
			case xproto.KeyReleaseEvent:
				hit[1] = true
			}
			if hit[0] && hit[1] {
				events <- hit
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		t.Fatal("Tiger viewer key did not reach actual X11 source")
	case e := <-done:
		t.Fatal("server ended", e)
	case <-events:
	}
	t.Log("stock TigerVNC viewer received all 480,000 exact native X11 pixels; viewer keyboard traversed RFB/TCP to actual X11 source key-press/release")
}
