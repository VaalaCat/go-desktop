//go:build linux && !android

package x11_test

import (
	"bytes"
	"context"
	"image"
	"image/draw"
	"image/png"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestOwnedX11ClipboardRoundTrip(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("explicit isolated Xvfb required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Separate connections (one acts as a local application and one represents
	// the remote panel); only use an explicitly test-owned server.
	open := func(allow bool) desktop.Desktop {
		p := x11.NewProvider(x11.Options{Display: display, AllowClipboard: allow})
		caps, e := p.Capabilities(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if caps.Clipboard != allow {
			t.Fatal(caps)
		}
		d, e := p.Open(ctx, desktop.Spec{})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	disabled := open(false)
	if err := disabled.(desktop.ClipboardSink).SetClipboard(ctx, desktop.ClipboardContent{Text: "never"}); err != desktop.ErrUnsupportedClipboard {
		t.Fatal(err)
	}
	a, b := open(true), open(true)
	set := func(d desktop.Desktop, c desktop.ClipboardContent) {
		t.Helper()
		if e := d.(desktop.ClipboardSink).SetClipboard(ctx, c); e != nil {
			t.Fatal(e)
		}
	}
	wait := func(d desktop.Desktop, c desktop.ClipboardContent) desktop.ClipboardSnapshot {
		t.Helper()
		for {
			s, ch, e := d.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if s.Sequence > 0 && s.Content.Text == c.Text && bytes.Equal(s.Content.PNG, c.PNG) {
				return s
			}
			select {
			case <-ctx.Done():
				t.Fatalf("clipboard mismatch: seq=%d textbytes=%d pngbytes=%d want=%d,%d", s.Sequence, len(s.Content.Text), len(s.Content.PNG), len(c.Text), len(c.PNG))
			case <-ch:
			}
		}
	}
	small := desktop.ClipboardContent{Text: "native 中文 🚀"}
	set(a, small)
	wait(b, small)
	// Independently request native X11 UTF8_STRING from a third connection.
	raw, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer raw.Close()
	root := xproto.Setup(raw).DefaultScreen(raw).Root
	w, e := xproto.NewWindowId(raw)
	if e != nil {
		t.Fatal(e)
	}
	if e = xproto.CreateWindowChecked(raw, 0, w, root, 0, 0, 1, 1, 0, xproto.WindowClassInputOnly, 0, 0, nil).Check(); e != nil {
		t.Fatal(e)
	}
	atom := func(s string) xproto.Atom {
		r, e := xproto.InternAtom(raw, false, uint16(len(s)), s).Reply()
		if e != nil {
			t.Fatal(e)
		}
		return r.Atom
	}
	selection, target, property := atom("CLIPBOARD"), atom("UTF8_STRING"), atom("INDEPENDENT_TEST")
	if e = xproto.ConvertSelectionChecked(raw, w, selection, target, property, 0).Check(); e != nil {
		t.Fatal(e)
	}
	read := make(chan xgb.Event, 1)
	go func() { v, _ := raw.WaitForEvent(); read <- v }()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case v := <-read:
		n, ok := v.(xproto.SelectionNotifyEvent)
		if !ok || n.Property != property {
			t.Fatalf("expected SelectionNotify: %+v", v)
		}
	}
	r, e := xproto.GetProperty(raw, true, w, property, target, 0, 1024).Reply()
	if e != nil || r == nil || string(r.Value[:r.ValueLen]) != small.Text {
		t.Fatalf("independent X11 request: %v %+v", e, r)
	}

	// Text and PNG each exceed the INCR chunk limit; exact bytes both ways.
	img := image.NewNRGBA(image.Rect(0, 0, 256, 256))
	rand.New(rand.NewSource(42)).Read(img.Pix)
	var pngData bytes.Buffer
	if e = png.Encode(&pngData, img); e != nil {
		t.Fatal(e)
	}
	big := desktop.ClipboardContent{Text: strings.Repeat("剪贴板", 20000), PNG: pngData.Bytes()}
	if len(big.PNG) < 64<<10 {
		t.Fatal("fixture too small")
	}
	set(b, big)
	snap := wait(a, big)
	// Mutation of the returned PNG cannot corrupt the stored clipboard.
	snap.Content.PNG[0] ^= 255
	stable := wait(a, big)
	if stable.Sequence != snap.Sequence {
		t.Fatal("unexpected clipboard change")
	}
	set(b, big)
	// No echo notification when observing identical data.
	time.Sleep(200 * time.Millisecond)
	if s := wait(a, big); s.Sequence != stable.Sequence {
		t.Fatal("duplicate clipboard event")
	}
	if output := os.Getenv("GO_DESKTOP_X11_CLIPBOARD_SCREENSHOT"); output != "" {
		// Display the actual received PNG bytes on an independent native window.
		// The SDK captures that real window and checks a pixel before saving.
		drawClipboardEvidence(t, ctx, raw, a, stable.Content.PNG, output)
	}
	set(a, small)
	wait(b, small)
	t.Logf("actual X11 CLIPBOARD: UTF-8 (%d bytes) + INCR UTF-8 (%d bytes) and PNG (%d bytes), bidirectional exact data, deduplicated", len(small.Text), len(big.Text), len(big.PNG))
}

func drawClipboardEvidence(t *testing.T, ctx context.Context, x *xgb.Conn, d desktop.Desktop, encoded []byte, out string) {
	t.Helper()
	m, e := png.Decode(bytes.NewReader(encoded))
	if e != nil {
		t.Fatal(e)
	}
	img := image.NewNRGBA(m.Bounds())
	draw.Draw(img, img.Bounds(), m, m.Bounds().Min, draw.Src)
	setup := xproto.Setup(x).DefaultScreen(x)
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
	check(xproto.CreateWindowChecked(x, setup.RootDepth, win, setup.Root, 40, 40, 720, 520, 0, xproto.WindowClassInputOutput, setup.RootVisual, xproto.CwBackPixel, []uint32{0x15324e}).Check())
	defer func() { _ = xproto.DestroyWindowChecked(x, win).Check() }()
	check(xproto.MapWindowChecked(x, win).Check())
	gc, e := xproto.NewGcontextId(x)
	if e != nil {
		t.Fatal(e)
	}
	font, e := xproto.NewFontId(x)
	if e != nil {
		t.Fatal(e)
	}
	check(xproto.OpenFontChecked(x, font, 5, "fixed").Check())
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(win), xproto.GcForeground|xproto.GcBackground|xproto.GcFont, []uint32{0xe8f4ff, 0x15324e, uint32(font)}).Check())
	for i, line := range []string{
		"GO-DESKTOP / NATIVE X11 CLIPBOARD",
		"Verified: independent X11 UTF8_STRING request",
		"Verified: bidirectional UTF-8 + PNG via native INCR",
		"180,000 UTF-8 bytes / 262,586 PNG bytes (exact)",
		"Actual received PNG rendered on this X11 surface:",
	} {
		check(xproto.ImageText8Checked(x, byte(len(line)), xproto.Drawable(win), gc, 32, int16(36+i*22), line).Check())
	}
	bgra := make([]byte, img.Bounds().Dx()*img.Bounds().Dy()*4)
	for y := 0; y < img.Bounds().Dy(); y++ {
		for xx := 0; xx < img.Bounds().Dx(); xx++ {
			i := (y*img.Bounds().Dx() + xx) * 4
			p := img.Pix[y*img.Stride+xx*4:]
			bgra[i], bgra[i+1], bgra[i+2] = p[2], p[1], p[0]
		}
	}
	for y := 0; y < img.Bounds().Dy(); y += 32 {
		rows := min(32, img.Bounds().Dy()-y)
		stride := img.Bounds().Dx() * 4
		check(xproto.PutImageChecked(x, xproto.ImageFormatZPixmap, xproto.Drawable(win), gc, uint16(img.Bounds().Dx()), uint16(rows), 32, int16(155+y), 0, setup.RootDepth, bgra[y*stride:(y+rows)*stride]).Check())
	}
	for {
		f, ch, e := d.Snapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if f.Buffer != nil && f.Buffer.Width >= 800 && f.Buffer.Height >= 600 && bytes.Equal(f.Buffer.Row(195, 72, 1)[:3], bgra[:3]) {
			screen := image.NewNRGBA(f.Buffer.Bounds())
			for y := 0; y < f.Buffer.Height; y++ {
				for xx := 0; xx < f.Buffer.Width; xx++ {
					q := f.Buffer.Row(y, xx, 1)
					i := y*screen.Stride + xx*4
					screen.Pix[i], screen.Pix[i+1], screen.Pix[i+2], screen.Pix[i+3] = q[2], q[1], q[0], 255
				}
			}
			file, e := os.Create(out)
			if e != nil {
				t.Fatal(e)
			}
			check(png.Encode(file, screen))
			check(file.Close())
			return
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("actual pasted image not captured")
		}
	}
}
