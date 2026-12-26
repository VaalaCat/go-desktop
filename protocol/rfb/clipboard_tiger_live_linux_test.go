//go:build linux && !android

package rfb

import (
	"bufio"
	"context"
	"encoding/base64"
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
	"github.com/VaalaCat/go-desktop/frame"
)

// Explicitly test-owned native TigerVNC X server and its RFB listener.
// Never accesses the user's active display.
func TestActualTigerVNCClipboardWire(t *testing.T) {
	display, addr := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY"), os.Getenv("GO_DESKTOP_TEST_TIGER_RFB")
	if display == "" || addr == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires isolated authenticated TigerVNC fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := x11.NewProvider(x11.Options{Display: display, AllowClipboard: true})
	d, e := p.Open(ctx, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	clip := d.(desktop.ClipboardSink)
	conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	c, e := Connect(ctx, conn, ClientConfig{AllowNone: true, EnableClipboard: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	type readResult struct {
		u frame.Update
		e error
	}
	reading := make(chan readResult, 1)
	go func() { u, e := c.ReadUpdate(); reading <- readResult{u, e} }()
	for !c.ExtendedClipboardSupported() {
		select {
		case <-ctx.Done():
			t.Fatal("TigerVNC caps absent")
		case r := <-reading:
			t.Fatal(r.e)
		case <-time.After(time.Millisecond):
		}
	}
	first := desktop.ClipboardContent{Text: "TigerVNC 服务端😀\n第二行"}
	if e = clip.SetClipboard(ctx, first); e != nil {
		t.Fatal(e)
	}
	waitClipboardContent(t, ctx, c, first)
	back := desktop.ClipboardContent{Text: "Go RFB 客户端🦉\n返回"}
	if e = c.SetClipboard(ctx, back); e != nil {
		t.Fatal(e)
	}
	waitClipboardContent(t, ctx, d.(desktop.ClipboardSource), back)
	if path := os.Getenv("GO_DESKTOP_TIGER_CLIPBOARD_SCREENSHOT"); path != "" {
		// Native GTK receives the real X11 selection as an independent
		// application; the screenshot is captured from actual Tiger RFB.
		const fixture = `
import base64, gi
gi.require_version("Gtk","3.0")
from gi.repository import Gtk,Gdk,GLib
text=Gtk.Clipboard.get(Gdk.SELECTION_CLIPBOARD).wait_for_text()
assert text is not None
w=Gtk.Window(title="TigerVNC native clipboard acceptance")
w.set_default_size(570,220)
box=Gtk.Box(orientation=Gtk.Orientation.VERTICAL,spacing=16)
box.set_border_width(20)
box.pack_start(Gtk.Label(label="go-desktop → Extended RFB Clipboard → TigerVNC → X11 GTK"),False,False,0)
v=Gtk.TextView();v.set_editable(False);v.get_buffer().set_text(text)
box.pack_start(v,True,True,0)
w.add(box);w.show_all()
def ready():
 print("READY:"+base64.b64encode(text.encode("utf-8")).decode("ascii"),flush=True)
 return False
GLib.timeout_add(150,ready)
Gtk.main()
`
		cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-u", "-c", fixture)
		cmd.Env = append(os.Environ(), "DISPLAY="+display, "GDK_BACKEND=x11", "XDG_CACHE_HOME="+t.TempDir())
		cmd.Stderr = os.Stderr
		out, e := cmd.StdoutPipe()
		if e != nil {
			t.Fatal(e)
		}
		if e = cmd.Start(); e != nil {
			t.Fatal(e)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		line := make(chan string, 1)
		go func() { s, _ := bufio.NewReader(out).ReadString('\n'); line <- s }()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case s := <-line:
			decoded, e := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(s, "READY:")))
			if e != nil || string(decoded) != back.Text {
				t.Fatal("independent GTK clipboard mismatch", string(decoded), e)
			}
		}
		if e = c.Request(image.Rect(0, 0, c.Info().Width, c.Info().Height), false); e != nil {
			t.Fatal(e)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case result := <-reading:
			if result.e != nil {
				t.Fatal(result.e)
			}
			buffer := result.u.Buffer
			img := image.NewNRGBA(buffer.Bounds())
			for y := 0; y < buffer.Height; y++ {
				for x := 0; x < buffer.Width; x++ {
					p := buffer.Row(y, x, 1)
					i := y*img.Stride + x*4
					img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = p[2], p[1], p[0], 255
				}
			}
			f, e := os.Create(path)
			if e != nil {
				t.Fatal(e)
			}
			if e = png.Encode(f, img); e != nil {
				f.Close()
				t.Fatal(e)
			}
			if e = f.Close(); e != nil {
				t.Fatal(e)
			}
		}
	}
	t.Log("Actual TigerVNC server 1.15, native X11 CLIPBOARD and standard RFB extended Unicode both directions")
}
