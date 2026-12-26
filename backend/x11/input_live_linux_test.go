//go:build linux && !android

package x11_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestOwnedX11TextAndPhysical(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly owned Xvfb")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	setup := xproto.Setup(x)
	n := int(setup.MaxKeycode) - int(setup.MinKeycode) + 1
	m, e := xproto.GetKeyboardMapping(x, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		t.Fatal(e)
	}
	stride := int(m.KeysymsPerKeycode)
	var spare byte
	for i := 0; i < n; i++ {
		empty := true
		for _, sym := range m.Keysyms[i*stride : (i+1)*stride] {
			if sym != 0 {
				empty = false
			}
		}
		if empty {
			spare = byte(int(setup.MinKeycode) + i)
			break
		}
	}
	if spare == 0 {
		t.Fatal("fixture has no spare key")
	}
	// This changes ONLY the explicit disposable fixture's mapping before
	// the SDK opens. With default consent off, TypeText never modifies keyboard mappings.
	syms := make([]xproto.Keysym, stride)
	syms[0] = 0x01004e2d
	if e = xproto.ChangeKeyboardMappingChecked(x, 1, xproto.Keycode(spare), byte(stride), syms).Check(); e != nil {
		t.Fatal(e)
	}
	// Real GTK entry verifies committed text, not merely injected keycodes.
	const gtk = `
import sys
import gi
gi.require_version("Gtk","3.0")
from gi.repository import Gtk, Gdk, GLib
w = Gtk.Window(title="go-desktop native text acceptance")
w.set_default_size(500,180)
box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL,spacing=16)
box.set_border_width(24)
box.pack_start(Gtk.Label(label="Native XTEST · XKB physical keys / mapped UTF-8"),False,False,0)
entry=Gtk.Entry()
box.pack_start(entry,False,False,0)
entry.connect("changed", lambda e: print("TEXT:"+e.get_text(),flush=True))
w.add(box)
w.show_all()
entry.grab_focus()
def announce():
 print("READY:"+str(w.get_window().get_xid()),flush=True)
 return False
GLib.timeout_add(100,announce)
Gtk.main()
`
	proc := exec.CommandContext(ctx, "/usr/bin/python3", "-u", "-c", gtk)
	proc.Env = append(os.Environ(), "DISPLAY="+display, "GDK_BACKEND=x11", "XDG_CACHE_HOME="+t.TempDir())
	proc.Stderr = os.Stderr
	p, e := proc.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = proc.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = proc.Process.Kill(); _ = proc.Wait() }()
	lines := make(chan string, 32)
	go func() {
		defer close(lines)
		scan := bufio.NewScanner(p)
		for scan.Scan() {
			select {
			case lines <- scan.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	next := func(prefix string) string {
		t.Helper()
		for {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case line, ok := <-lines:
				if !ok {
					t.Fatal("GTK fixture exited")
				}
				if strings.HasPrefix(line, prefix) {
					return strings.TrimPrefix(line, prefix)
				}
			}
		}
	}
	id, e := strconv.ParseUint(next("READY:"), 10, 32)
	if e != nil {
		t.Fatal(e)
	}
	if e = xproto.SetInputFocusChecked(x, xproto.InputFocusParent, xproto.Window(id), 0).Check(); e != nil {
		t.Fatal(e)
	}
	provider := x11.NewProvider(x11.Options{Display: display, AllowInput: true})
	caps, e := provider.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !caps.PhysicalKeys || !caps.TextInput {
		t.Fatalf("missing capability %+v", caps)
	}
	d, e := provider.Open(ctx, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	physical := d.(desktop.PhysicalKeySink)
	text := d.(desktop.TextSink)
	if e = physical.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e = physical.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
		t.Fatal(e)
	}
	if got := next("TEXT:"); got != "a" {
		t.Fatalf("physical HID A: %q", got)
	}
	if e = text.TypeText(ctx, "A中"); e != nil {
		t.Fatal(e)
	}
	if got := next("TEXT:"); got != "aA" {
		t.Fatal(got)
	}
	if got := next("TEXT:"); got != "aA中" {
		t.Fatal(got)
	}
	if e = text.TypeText(ctx, "a🦉"); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatalf("expected entire input rejected: %v", e)
	}
	// If unsupported string had leaked its prefix or modifiers, actual
	// GTK text following a second physical key would not match.
	if e = physical.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e = d.(desktop.InputResetter).ResetInput(ctx); e != nil {
		t.Fatal(e)
	}
	if got := next("TEXT:"); got != "aA中a" {
		t.Fatal(got)
	}
	state, e := xproto.QueryKeymap(x).Reply()
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range state.Keys {
		if v != 0 {
			t.Fatal(fmt.Sprintf("stuck key state: %x", state.Keys))
		}
	}

	t.Log("real isolated GTK entry: HID A press/release + native mapped Unicode XTEST committed aA中a, unsupported text rejected preflight, reset released all synthesized keys")
	// Explicitly opted-in path: lease otherwise unused keys on this owned
	// X server only, commit unmapped CJK/supplementary Unicode in GTK,
	// then verify the exact original keyboard mapping is restored.
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	orig, e := xproto.GetKeyboardMapping(x, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		t.Fatal(e)
	}
	opt := x11.NewProvider(x11.Options{Display: display, AllowInput: true, AllowClipboard: true, AllowTemporaryTextKeymap: true})
	d2, e := opt.Open(ctx, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer d2.Close()
	const clipboardSentinel = "clipboard must remain intact 剪贴板"
	if e = d2.(desktop.ClipboardSink).SetClipboard(ctx, desktop.ClipboardContent{Text: clipboardSentinel}); e != nil {
		t.Fatal(e)
	}
	if e = d2.(desktop.TextSink).TypeText(ctx, "文🦉测试，。!?🚀"); e != nil {
		t.Fatal(e)
	}
	want := "aA中a"
	for _, r := range "文🦉测试，。!?🚀" {
		want += string(r)
		if got := next("TEXT:"); got != want {
			t.Fatalf("leased Unicode prefix: got %q want %q", got, want)
		}
	}
	clip, _, e := d2.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
	if e != nil || clip.Content.Text != clipboardSentinel {
		t.Fatalf("Unicode text injection modified clipboard: %v", e)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if e = d2.(desktop.TextSink).TypeText(canceled, "never"); !errors.Is(e, context.Canceled) {
		t.Fatalf("canceled text: %v", e)
	}
	// A physical key held by this controller must not be disturbed or
	// temporarily released to type text. Reset releases only SDK keys.
	if e = d2.(desktop.PhysicalKeySink).KeyPhysical(ctx, desktop.KeyUsageLeftShift, true); e != nil {
		t.Fatal(e)
	}
	if e = d2.(desktop.TextSink).TypeText(ctx, "never"); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatalf("held modifier text: %v", e)
	}
	if e = d2.(desktop.PhysicalKeySink).KeyPhysical(ctx, desktop.KeyUsageLeftShift, false); e != nil {
		t.Fatal(e)
	}
	if path := os.Getenv("GO_DESKTOP_X11_INPUT_SCREENSHOT"); path != "" {
		// Wait for the real GTK redraw, then capture SDK framebuffer.
		time.Sleep(300 * time.Millisecond)
		snapshot, _, err := d2.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		buf := snapshot.Buffer
		img := image.NewNRGBA(buf.Bounds())
		for y := 0; y < buf.Height; y++ {
			for xx := 0; xx < buf.Width; xx++ {
				p := buf.Row(y, xx, 1)
				i := y*img.Stride + xx*4
				img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = p[2], p[1], p[0], 255
			}
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = png.Encode(f, img); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if e = d2.Close(); e != nil {
		t.Fatal(e)
	}
	restored, e := xproto.GetKeyboardMapping(x, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		t.Fatal(e)
	}
	if orig.KeysymsPerKeycode != restored.KeysymsPerKeycode || len(orig.Keysyms) != len(restored.Keysyms) {
		t.Fatal("mapping shape changed")
	}
	for i := range orig.Keysyms {
		if orig.Keysyms[i] != restored.Keysyms[i] {
			t.Fatalf("keymap not restored at %d", i)
		}
	}
	t.Log("real GTK committed unmapped 文🦉测试，。!?🚀 through opt-in leased X11 keycodes; entire keymap restored")
}
