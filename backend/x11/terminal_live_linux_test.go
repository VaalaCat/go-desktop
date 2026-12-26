//go:build linux && !android

package x11_test

import (
	"context"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestOwnedX11TerminalText(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("explicitly owned X11 fixture required")
	}
	terminal, e := exec.LookPath("xfce4-terminal")
	if e != nil {
		t.Skip("xfce4-terminal unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	x, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	setup := xproto.Setup(x)
	root := setup.DefaultScreen(x).Root
	n := byte(int(setup.MaxKeycode) - int(setup.MinKeycode) + 1)
	original, e := xproto.GetKeyboardMapping(x, setup.MinKeycode, n).Reply()
	check(e)
	work := t.TempDir()
	script := filepath.Join(work, "read.py")
	result := filepath.Join(work, "line.bin")
	// The process reads only data bytes; it never executes submitted text.
	check(os.WriteFile(script, []byte("import sys,time\nprint('GO-DESKTOP / NATIVE TERMINAL INPUT',flush=True)\nprint('Type UTF-8 and press Enter (data-only reader).',flush=True)\nline=sys.stdin.buffer.readline()\nopen(sys.argv[1],'wb').write(line)\nprint('Received %d UTF-8 bytes.' % len(line),flush=True)\ntime.sleep(20)\n"), 0600))
	title := "go-desktop owned terminal"
	cmd := exec.CommandContext(ctx, terminal, "--disable-server", "--title="+title, "--geometry=70x15", "--execute", "/usr/bin/python3", "-u", script, result)
	cmd.Env = append(os.Environ(), "DISPLAY="+display, "GDK_BACKEND=x11", "LC_ALL=C.UTF-8", "HOME="+work, "XDG_CONFIG_HOME="+work, "XDG_CACHE_HOME="+work, "XDG_STATE_HOME="+work, "DBUS_SESSION_BUS_ADDRESS=disabled:")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	check(cmd.Start())
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	var win xproto.Window
	for win == 0 {
		tree, e := xproto.QueryTree(x, root).Reply()
		check(e)
		for _, child := range tree.Children {
			prop, e := xproto.GetProperty(x, false, child, xproto.AtomWmName, xproto.AtomAny, 0, 256).Reply()
			if e == nil && prop != nil && strings.Contains(string(prop.Value), title) {
				win = child
				break
			}
		}
		if win == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("terminal window not mapped")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	check(xproto.SetInputFocusChecked(x, xproto.InputFocusParent, win, 0).Check())
	// Allow terminal startup and data reader initialization before injection.
	time.Sleep(300 * time.Millisecond)
	d, e := x11.NewProvider(x11.Options{Display: display, AllowInput: true, AllowClipboard: true, AllowTemporaryTextKeymap: true}).Open(ctx, desktop.Spec{})
	check(e)
	defer d.Close()
	sentinel := desktop.ClipboardContent{Text: "must remain unchanged 剪贴板"}
	check(d.(desktop.ClipboardSink).SetClipboard(ctx, sentinel))
	const want = "中文测试，。!? 🦉🚀"
	check(d.(desktop.TextSink).TypeText(ctx, want))
	phys := d.(desktop.PhysicalKeySink)
	check(phys.KeyPhysical(ctx, desktop.KeyUsageEnter, true))
	check(phys.KeyPhysical(ctx, desktop.KeyUsageEnter, false))
	var got []byte
	for {
		got, e = os.ReadFile(result)
		if e == nil && len(got) > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("terminal reader did not receive line")
		case <-time.After(25 * time.Millisecond):
		}
	}
	if string(got) != want+"\n" {
		t.Fatalf("terminal UTF-8 mismatch: got %q want %q", got, want+"\n")
	}
	s, _, e := d.(desktop.ClipboardSource).ClipboardSnapshot(ctx)
	check(e)
	if s.Content.Text != sentinel.Text {
		t.Fatal("terminal input changed clipboard")
	}
	if path := os.Getenv("GO_DESKTOP_X11_TERMINAL_SCREENSHOT"); path != "" {
		time.Sleep(300 * time.Millisecond)
		f, _, e := d.Snapshot(ctx)
		check(e)
		b := f.Buffer
		img := image.NewNRGBA(b.Bounds())
		for y := 0; y < b.Height; y++ {
			for xx := 0; xx < b.Width; xx++ {
				p := b.Row(y, xx, 1)
				i := y*img.Stride + xx*4
				img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = p[2], p[1], p[0], 255
			}
		}
		out, e := os.Create(path)
		check(e)
		check(png.Encode(out, img))
		check(out.Close())
	}
	check(d.Close())
	restored, e := xproto.GetKeyboardMapping(x, setup.MinKeycode, n).Reply()
	check(e)
	if restored.KeysymsPerKeycode != original.KeysymsPerKeycode || len(restored.Keysyms) != len(original.Keysyms) {
		t.Fatal("map shape changed")
	}
	for i := range original.Keysyms {
		if original.Keysyms[i] != restored.Keysyms[i] {
			t.Fatalf("map changed at %d", i)
		}
	}
	t.Logf("real xfce4-terminal/VTE PTY delivered %d exact UTF-8 bytes (including physical Enter newline): %q; clipboard preserved; entire keymap restored", len(got), got)
}
