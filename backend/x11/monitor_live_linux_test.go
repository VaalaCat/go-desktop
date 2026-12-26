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
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

func TestOwnedXRandRMonitorCapture(t *testing.T) {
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
	x, e := xgb.NewConnDisplay(display)
	check(e)
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	check(randr.Init(x))
	_, e = randr.QueryVersion(x, 1, 5).Reply()
	check(e)
	res, e := randr.GetScreenResourcesCurrent(x, root).Reply()
	check(e)
	var output randr.Output
	for _, id := range res.Outputs {
		o, e := randr.GetOutputInfo(x, id, res.ConfigTimestamp).Reply()
		check(e)
		if o.Connection == randr.ConnectionConnected && o.Crtc != 0 {
			output = id
			break
		}
	}
	if output == 0 {
		t.Fatal("no active output")
	}
	atom := func(n string) xproto.Atom {
		r, e := xproto.InternAtom(x, false, uint16(len(n)), n).Reply()
		check(e)
		return r.Atom
	}
	leftAtom, rightAtom := atom("GO_DESKTOP_LEFT"), atom("GO_DESKTOP_RIGHT")
	// RandR logical monitor definitions on the actual 800x600 root. This
	// fixture creates real selectable native monitor rectangles; it is not
	// asserting that two physical devices are attached.
	set := func(name xproto.Atom, xoff, width int16, outputs []randr.Output) {
		m := randr.MonitorInfo{Name: name, X: xoff, Y: 0, Width: uint16(width), Height: 600, WidthInMillimeters: 100, HeightInMillimeters: 150, NOutput: uint16(len(outputs)), Outputs: outputs}
		check(randr.SetMonitorChecked(x, root, m).Check())
	}
	set(leftAtom, 0, 400, nil)
	set(rightAtom, 400, 400, []randr.Output{output})
	defer randr.DeleteMonitor(x, root, leftAtom)
	defer randr.DeleteMonitor(x, root, rightAtom)
	p := x11.NewProvider(x11.Options{Display: display, AllowInput: true, TrustDamage: true})
	ds, e := p.ListDisplays(ctx)
	check(e)
	var left, right desktop.Display
	for _, d := range ds {
		if d.Name == "GO_DESKTOP_LEFT" {
			left = d
		}
		if d.Name == "GO_DESKTOP_RIGHT" {
			right = d
		}
	}
	if left.ID == "" || right.ID == "" || left.Bounds != image.Rect(0, 0, 400, 600) || right.Bounds != image.Rect(400, 0, 800, 600) {
		t.Fatalf("missing native monitor geometry %+v", ds)
	}
	if _, e = p.DisplayModes(ctx, right.ID); !errors.Is(e, desktop.ErrUnsupportedDisplayMode) {
		t.Fatalf("monitor-specific mode not safely rejected %v", e)
	}
	// Actual root pixels: two colored regions with per-monitor labels.
	gc, e := xproto.NewGcontextId(x)
	check(e)
	font, e := xproto.NewFontId(x)
	check(e)
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(root), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0x7a2817, 0x7a2817, uint32(font)}).Check())
	draw := func(xoff int16, bg uint32, lines []string) {
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground, []uint32{bg}).Check())
		check(xproto.PolyFillRectangleChecked(x, xproto.Drawable(root), gc, []xproto.Rectangle{{X: xoff, Y: 0, Width: 400, Height: 600}}).Check())
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground|xproto.GcBackground, []uint32{0xffffff, bg}).Check())
		for i, line := range lines {
			check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(root), gc, xoff+20, int16(60+i*24), line).Check())
		}
	}
	draw(0, 0x7a2817, []string{"LEFT / native RandR monitor", "Origin 0,0 / Size 400x600"})
	draw(400, 0x136f63, []string{"GO-DESKTOP / RIGHT monitor", "Origin 400,0 / Size 400x600", "Native crop and translated cursor/input", "RFB framebuffer is only this monitor"})
	check(xproto.WarpPointerChecked(x, 0, root, 0, 0, 0, 0, 450, 120).Check())
	s, e := engine.Open(ctx, p, desktop.Spec{DisplayID: right.ID})
	check(e)
	defer s.Close()
	view := s.Attach(true)
	defer view.Close()
	server, peer := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- rfb.NewServer(view, rfb.ServerConfig{AllowNone: true}).ServeConn(ctx, server) }()
	c, e := rfb.Connect(ctx, peer, rfb.ClientConfig{AllowNone: true, EnableCursor: true})
	check(e)
	defer c.Close()
	rect := image.Rect(0, 0, 400, 600)
	check(c.Request(rect, false))
	u, e := c.ReadUpdate()
	check(e)
	if u.Buffer.Bounds() != rect {
		t.Fatal("monitor capture returned whole root")
	}
	pixel := func(x, y int) uint32 {
		q := u.Buffer.Row(y, x, 1)
		return uint32(q[2])<<16 | uint32(q[1])<<8 | uint32(q[0])
	}
	if pixel(10, 10) != 0x136f63 || pixel(390, 590) != 0x136f63 {
		t.Fatal("right native crop contains wrong pixels")
	}
	cur, ok := c.Cursor()
	for !ok || !cur.Visible {
		// A native configuration event arriving immediately after Open can
		// temporarily suppress coordinates until the fresh monitor frame.
		check(c.Request(rect, true))
		u, e = c.ReadUpdate()
		check(e)
		cur, ok = c.Cursor()
	}
	if cur.Position != image.Pt(50, 120) {
		t.Fatalf("right cursor not monitor-relative: %+v", cur)
	}
	// Outside-monitor damage must not emit a framebuffer update. Then an
	// actual right-monitor patch must arrive at monitor-local coordinates.
	check(c.Request(rect, true))
	type result struct {
		u frame.Update
		e error
	}
	updates := make(chan result, 1)
	go func() { f, e := c.ReadUpdate(); updates <- result{f, e} }()
	paintPatch := func(xoff int16) {
		check(xproto.ChangeGCChecked(x, gc, xproto.GcForeground, []uint32{0xffdd33}).Check())
		check(xproto.PolyFillRectangleChecked(x, xproto.Drawable(root), gc, []xproto.Rectangle{{X: xoff, Y: 200, Width: 10, Height: 10}}).Check())
	}
	paintPatch(50)
	select {
	case got := <-updates:
		t.Fatalf("outside-monitor change emitted update: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	paintPatch(430)
	select {
	case got := <-updates:
		check(got.e)
		u = got.u
		if len(u.Damage) == 0 || pixel(34, 204) != 0xffdd33 {
			t.Fatalf("right patch not locally mapped: %+v", u)
		}
	case <-ctx.Done():
		t.Fatal("inside-monitor damage did not arrive")
	}
	// Input local (60,140) must arrive as root (460,140), not left monitor.
	check(c.SendInput(desktop.Event{Kind: desktop.Pointer, Position: image.Pt(60, 140)}))
	for {
		pos, e := xproto.QueryPointer(x, root).Reply()
		check(e)
		if pos.RootX == 460 && pos.RootY == 140 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("root pointer translation failed")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for {
		cur, ch, e := s.CursorSnapshot(ctx)
		check(e)
		if cur.Visible && cur.Position == image.Pt(60, 140) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("cursor did not translate input")
		case <-ch:
		}
	}
	if path := os.Getenv("GO_DESKTOP_TEST_MONITOR_PNG"); path != "" {
		im := image.NewNRGBA(rect)
		for y := 0; y < 600; y++ {
			for x := 0; x < 400; x++ {
				q := u.Buffer.Row(y, x, 1)
				i := y*im.Stride + x*4
				im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = q[2], q[1], q[0], 255
			}
		}
		f, e := os.Create(path)
		check(e)
		check(png.Encode(f, im))
		check(f.Close())
	}
	// Same-size engine switch preserves the existing RFB connection and
	// changes the native source pixels. Cursor on the other monitor is hidden.
	check(c.Request(rect, true))
	check(s.Switch(ctx, desktop.Spec{DisplayID: left.ID}))
	for {
		u, e = c.ReadUpdate()
		check(e)
		if pixel(10, 10) == 0x7a2817 {
			break
		}
		check(c.Request(rect, true))
	}
	cur, _, e = s.CursorSnapshot(ctx)
	check(e)
	if cur.Visible {
		t.Fatalf("cursor outside selected monitor shown: %+v", cur)
	}
	// Change an unselected monitor definition while root remains 800x600.
	// Inventory watcher must detect same-root-size native topology change.
	watch := s.WatchDisplays(ctx, 250*time.Millisecond)
	initial := <-watch
	if initial.Err != nil {
		t.Fatal(initial)
	}
	check(randr.DeleteMonitorChecked(x, root, rightAtom).Check())
	seen := false
	for !seen {
		select {
		case update := <-watch:
			if update.Err != nil {
				t.Fatal(update.Err)
			}
			found := false
			for _, d := range update.Displays {
				if d.ID == right.ID {
					found = true
				}
			}
			seen = !found
		case <-ctx.Done():
			t.Fatal("same-size monitor removal not detected")
		}
	}
	// Removing the selected native monitor must invalidate capture; never
	// silently fall back to a different monitor.
	check(randr.DeleteMonitorChecked(x, root, leftAtom).Check())
	for {
		_, ch, e := s.Snapshot(ctx)
		if e != nil {
			if !errors.Is(e, desktop.ErrDisplayModeUnavailable) {
				t.Fatal(e)
			}
			break
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("removed selected monitor did not invalidate capture")
		}
	}
	t.Log("PASS actual RandR monitor selection and native subrectangle pixels; cursor (450,120)->(50,120), input (60,140)->root (460,140), outside-monitor damage suppressed, local patch mapped, same-size RFB switch, native monitor removal and inventory event")
	_ = c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("RFB server shutdown")
	}
}
