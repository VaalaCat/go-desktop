//go:build linux && !android

package godesktop

import (
	"context"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"image"
	"os"
	"testing"
	"time"
)

func TestOwnedX11EasySDK(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" || os.Getenv("DISPLAY") == "" {
		t.Skip("explicit test-owned X11 display required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	s, err := Open(ctx, WithBackend("x11"), WithInput(), WithClipboard())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	size, err := s.Size(ctx)
	if err != nil || size != image.Pt(800, 600) {
		t.Fatal(size, err)
	}
	initial, err := s.Snapshot(ctx)
	if err != nil || initial.Size != size || initial.Pixels == nil {
		t.Fatal(initial, err)
	}
	initial.Close()
	f, err := s.Screenshot(ctx)
	if err != nil || f.Bounds().Size() != size {
		t.Fatal(err)
	}
	conn, err := xgb.NewConn()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	screen := xproto.Setup(conn).DefaultScreen(conn)
	root := screen.Root
	// Draw a real native X11 window in the test-owned display only.
	before, err := s.Capture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	win, err := xproto.NewWindowId(conn)
	if err != nil {
		t.Fatal(err)
	}
	if err = xproto.CreateWindowChecked(conn, screen.RootDepth, win, root, 40, 40, 700, 500, 0, xproto.WindowClassInputOutput, screen.RootVisual, xproto.CwBackPixel, []uint32{0x173b58}).Check(); err != nil {
		t.Fatal(err)
	}
	if err = xproto.MapWindowChecked(conn, win).Check(); err != nil {
		t.Fatal(err)
	}
	gc, err := xproto.NewGcontextId(conn)
	if err != nil {
		t.Fatal(err)
	}
	if err = xproto.CreateGCChecked(conn, gc, xproto.Drawable(win), xproto.GcForeground, []uint32{0x2be2b2}).Check(); err != nil {
		t.Fatal(err)
	}
	if err = xproto.PolyFillRectangleChecked(conn, xproto.Drawable(win), gc, []xproto.Rectangle{{X: 44, Y: 120, Width: 600, Height: 120}}).Check(); err != nil {
		t.Fatal(err)
	}
	if err = xproto.ChangeGCChecked(conn, gc, xproto.GcForeground, []uint32{0xffffff}).Check(); err != nil {
		t.Fatal(err)
	}
	if err = xproto.ImageText8Checked(conn, 23, xproto.Drawable(win), gc, 44, 60, "go-desktop P20 Snapshot!").Check(); err != nil {
		t.Fatal(err)
	}
	for {
		next, err := s.WaitFrame(ctx, before.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		before = next
		p, err := s.Pixel(ctx, 100, 175)
		if err != nil {
			t.Fatal(err)
		}
		if p.R == 0x2b && p.G == 0xe2 && p.B == 0xb2 {
			break
		}
	}
	fresh, err := s.WaitSnapshot(ctx, initial.Sequence, SnapshotCPU)
	if err != nil || fresh.Pixels.Row(175, 100, 1)[1] != 0xe2 {
		t.Fatal(fresh, err)
	}
	fresh.Close()
	if path := os.Getenv("GO_DESKTOP_EASY_SCREENSHOT"); path != "" {
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		err = s.WritePNG(ctx, out)
		out.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Move(ctx, 123, 234); err != nil {
		t.Fatal(err)
	}
	got, err := xproto.QueryPointer(conn, root).Reply()
	if err != nil || got.RootX != 123 || got.RootY != 234 {
		t.Fatal(got, err)
	}
	if err = s.Click(ctx, 123, 234); err != nil {
		t.Fatal(err)
	}
	// Clipboard remains explicitly authorized; this is a test-owned desktop.
	t.Log("root package Open, standard screenshot, native size, actual XTEST move/click verified")
}
