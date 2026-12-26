//go:build linux && !android

package x11_test

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

func TestOwnedX11NativeRoundTrip(t *testing.T) {
	// Never run against whatever DISPLAY happens to be active. The runner
	// explicitly provisions an authenticated, test-owned isolated Xvfb server.
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicit isolated X11 fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	setup := xproto.Setup(x)
	root := setup.DefaultScreen(x)
	if root.WidthInPixels != 800 || root.HeightInPixels != 600 {
		t.Fatal("fixture must be 800x600")
	}
	win, e := xproto.NewWindowId(x)
	if e != nil {
		t.Fatal(e)
	}
	const blue = 0x20466b
	const green = 0x136f63
	mask := uint32(xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease)
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(xproto.CreateWindowChecked(x, root.RootDepth, win, root.Root, 36, 42, 728, 516, 0, xproto.WindowClassInputOutput, root.RootVisual, xproto.CwBackPixel|xproto.CwEventMask, []uint32{blue, mask}).Check())
	useStdio := os.Getenv("GO_DESKTOP_NATIVE_STDIO_BIN")
	title := "go-desktop native X11 fixture"
	check(xproto.ChangePropertyChecked(x, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check())
	check(xproto.MapWindowChecked(x, win).Check())
	check(xproto.SetInputFocusChecked(x, xproto.InputFocusParent, win, xproto.TimeCurrentTime).Check())
	font, e := xproto.NewFontId(x)
	if e != nil {
		t.Fatal(e)
	}
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	gc, e := xproto.NewGcontextId(x)
	if e != nil {
		t.Fatal(e)
	}
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(win), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xffffff, blue, uint32(font)}).Check())
	draw := func(bg uint32, changed bool) {
		check(xproto.ChangeWindowAttributesChecked(x, win, xproto.CwBackPixel, []uint32{bg}).Check())
		check(xproto.ClearAreaChecked(x, false, win, 0, 0, 728, 516).Check())
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground|xproto.GcBackground, []uint32{0xffffff, bg}).Check())
		pathLabel := "ZRLE lossless RFB - isolated Xvfb desktop"
		if useStdio != "" {
			pathLabel = "RFB stdio - one persistent native process (no RFB port)"
		}
		for i, line := range []string{"GO-DESKTOP / NATIVE X11", "Actual X server window - not a memory framebuffer", "XGB GetImage + DAMAGE + XTEST", pathLabel} {
			check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(win), gc, 28, int16(35+i*24), line).Check())
		}
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground, []uint32{0xe8f4ff}).Check())
		check(xproto.PolyFillRectangleChecked(x, xproto.Drawable(win), gc, []xproto.Rectangle{{X: 28, Y: 152, Width: 672, Height: 310}}).Check())
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground|xproto.GcBackground, []uint32{0x193149, 0xe8f4ff}).Check())
		var lines []string
		if changed {
			lines = []string{"CAPTURE VERIFIED", "A native X11 window changed color.", "RFB client received the changed pixels."}
		} else {
			lines = []string{"INITIAL FRAME", "The next native redraw changes this panel."}
		}
		for i, line := range lines {
			check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(win), gc, 52, int16(196+i*30), line).Check())
		}
		_, err := xproto.GetInputFocus(x).Reply()
		check(err)
	}
	draw(blue, false)
	p := x11.NewProvider(x11.Options{Display: display, AllowInput: true})
	caps, e := p.Capabilities(ctx)
	check(e)
	if !caps.Capture || !caps.Input {
		t.Fatal(caps)
	}
	var conn io.ReadWriteCloser
	done := make(chan error, 1)
	var child *exec.Cmd
	waited := false
	if useStdio != "" {
		child = exec.CommandContext(ctx, useStdio, "native-stdio", "-allow-input", "-fps", "30")
		child.Stderr = os.Stderr
		child.Env = append(os.Environ(), "DISPLAY="+display)
		w, e := child.StdinPipe()
		check(e)
		r, e := child.StdoutPipe()
		check(e)
		check(child.Start())
		defer func() {
			if !waited {
				_ = child.Process.Kill()
				_ = child.Wait()
			}
		}()
		conn, e = stdio.New(r, w)
		check(e)
		t.Logf("single native stdio child started pid=%d", child.Process.Pid)
	} else {
		d, e := p.Open(ctx, desktop.Spec{})
		check(e)
		defer d.Close()
		a, z := net.Pipe()
		srv := rfb.NewServer(d, rfb.ServerConfig{AllowNone: true})
		go func() { done <- srv.ServeConn(ctx, a) }()
		conn = z
	}
	c, e := rfb.Connect(ctx, conn, rfb.ClientConfig{AllowNone: true})
	check(e)
	defer c.Close()
	r := image.Rect(0, 0, 800, 600)
	get := func(inc bool) frame.Update { check(c.Request(r, inc)); u, e := c.ReadUpdate(); check(e); return u }
	pixel := func(u frame.Update, x, y int) uint32 {
		p := u.Buffer.Row(y, x, 1)
		return uint32(p[2])<<16 | uint32(p[1])<<8 | uint32(p[0])
	}
	u := get(false)
	if col := pixel(u, 45, 51); col != blue {
		t.Fatalf("initial actual window pixel = %06x want %06x", col, blue)
	}
	draw(green, true)
	for i := 0; i < 5; i++ {
		u = get(true)
		if pixel(u, 45, 51) == green {
			break
		}
	}
	if col := pixel(u, 45, 51); col != green {
		t.Fatalf("redraw pixel = %06x want %06x", col, green)
	}
	// Verify actual XTEST input reaches this X11 window, not just a mock sink.
	check(c.SendInput(desktop.Event{Kind: desktop.Pointer, Position: image.Pt(180, 220), Buttons: 1}))
	check(c.SendInput(desktop.Event{Kind: desktop.Pointer, Position: image.Pt(180, 220), Buttons: 0}))
	check(c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}))
	check(c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: false}))
	count := make(chan [4]bool, 1)
	go func() {
		var got [4]bool
		for {
			ev, er := x.WaitForEvent()
			if ev == nil && er == nil {
				return
			}
			switch event := ev.(type) {
			case xproto.ButtonPressEvent:
				if event.Detail == 1 && event.RootX == 180 && event.RootY == 220 {
					got[0] = true
				}
			case xproto.ButtonReleaseEvent:
				if event.Detail == 1 {
					got[1] = true
				}
			case xproto.KeyPressEvent:
				if event.Detail != 0 {
					got[2] = true
				}
			case xproto.KeyReleaseEvent:
				if event.Detail != 0 {
					got[3] = true
				}
			}
			if got[0] && got[1] && got[2] && got[3] {
				count <- got
				return
			}
		}
	}()
	select {
	case g := <-count:
		t.Logf("X server delivered actual mouse/key down/up to test window: %v", g)
	case <-ctx.Done():
		t.Fatal("XTEST events not delivered", ctx.Err())
	}
	// Capture final pixels from the RFB client (not a fabricated PNG).
	u = get(false)
	if fn := os.Getenv("GO_DESKTOP_X11_SCREENSHOT"); fn != "" {
		im := image.NewNRGBA(u.Buffer.Bounds())
		for y := 0; y < u.Buffer.Height; y++ {
			for x := 0; x < u.Buffer.Width; x++ {
				q := u.Buffer.Row(y, x, 1)
				i := y*im.Stride + x*4
				im.Pix[i] = q[2]
				im.Pix[i+1] = q[1]
				im.Pix[i+2] = q[0]
				im.Pix[i+3] = 255
			}
		}
		f, e := os.Create(fn)
		check(e)
		check(png.Encode(f, im))
		check(f.Close())
		t.Logf("actual RFB screenshot saved: %s", fn)
	}
	t.Logf("PASS native X11 root capture %dx%d; before %#x, after %#x", u.Buffer.Width, u.Buffer.Height, blue, green)
	_ = c.Close()
	if child != nil {
		waited = true
		go func() { done <- child.Wait() }()
	}
	select {
	case e := <-done:
		if e != nil {
			if child != nil {
				t.Fatalf("stdio child did not exit cleanly: %v", e)
			}
			t.Log(fmt.Sprintf("server close: %v", e))
		} else if child != nil {
			t.Log("PASS persistent stdio child exited cleanly after RFB EOF")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RFB server did not stop")
	}
}
