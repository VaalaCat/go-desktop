//go:build linux && !android

package rfb

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestSourceTypeTextX11(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires explicitly owned Xvfb")
	}
	xterm, err := exec.LookPath("xterm")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	x, err := xgb.NewConnDisplay(display)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Map the fixture's Unicode symbols before the X11 input backend opens.
	// Only the disposable display's keymap is touched.
	setup := xproto.Setup(x)
	count := byte(int(setup.MaxKeycode) - int(setup.MinKeycode) + 1)
	mapping, err := xproto.GetKeyboardMapping(x, setup.MinKeycode, count).Reply()
	check(err)
	stride := int(mapping.KeysymsPerKeycode)
	nextSymbol := 0
	symbols := []xproto.Keysym{0x01004e2d, 0x01006587}
	for i := range int(count) {
		original := mapping.Keysyms[i*stride : (i+1)*stride]
		unused := true
		for _, sym := range original {
			unused = unused && sym == 0
		}
		if unused {
			code := xproto.Keycode(int(setup.MinKeycode) + i)
			replacement := make([]xproto.Keysym, stride)
			replacement[0] = symbols[nextSymbol]
			check(xproto.ChangeKeyboardMappingChecked(x, 1, code, byte(stride), replacement).Check())
			defer func() { check(xproto.ChangeKeyboardMappingChecked(x, 1, code, byte(stride), original).Check()) }()
			nextSymbol++
			if nextSymbol == len(symbols) {
				break
			}
		}
	}
	if nextSymbol != len(symbols) {
		t.Fatal("no unused X11 keycodes for the Chinese fixture")
	}

	// Run a data-only reader in a real xterm. It copies only the expected number
	// of bytes into a file and never interprets the typed text as commands.
	const title = "go-desktop RFB text test"
	work := t.TempDir()
	ready, result := filepath.Join(work, "ready"), filepath.Join(work, "text")
	proc := exec.CommandContext(ctx, xterm, "-u8", "-title", title, "-e", "/bin/sh", "-c",
		`stty raw -echo; : > "$1"; head -c 9 > "$2"; sleep 10`, "rfb-fixture", ready, result)
	proc.Env = append(os.Environ(), "DISPLAY="+display, "LC_ALL=C.UTF-8", "HOME="+work, "XENVIRONMENT=/dev/null")
	proc.Stderr = os.Stderr
	check(proc.Start())
	defer func() { _ = proc.Process.Kill(); _ = proc.Wait() }()
	var win xproto.Window
	for win == 0 {
		if _, err := os.Stat(ready); err == nil {
			tree, err := xproto.QueryTree(x, root).Reply()
			check(err)
			for _, child := range tree.Children {
				name, err := xproto.GetProperty(x, false, child, xproto.AtomWmName, xproto.AtomAny, 0, 50).Reply()
				if err == nil && name != nil && string(name.Value) == title {
					win = child
					break
				}
			}
		}
		if win == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("xterm fixture did not become ready")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	check(xproto.SetInputFocusChecked(x, xproto.InputFocusParent, win, 0).Check())
	backend, err := x11.NewProvider(x11.Options{Display: display, AllowInput: true}).Open(ctx, desktop.Spec{})
	check(err)
	defer backend.Close()
	a, b := net.Pipe()
	serverDone := make(chan error, 1)
	go func() { serverDone <- NewServer(backend, ServerConfig{AllowNone: true}).ServeConn(ctx, a) }()
	defer func() { b.Close(); <-serverDone }()
	c, err := Connect(ctx, b, ClientConfig{AllowNone: true})
	check(err)
	source := NewSource(c)
	startSource(t, ctx, source)
	_, _, err = source.Snapshot(ctx)
	check(err)
	check(source.TypeText(ctx, "aA!"))
	check(source.TypeText(ctx, "中文"))
	for {
		got, _ := os.ReadFile(result)
		if string(got) == "aA!中文" {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("xterm received %q, want %q", got, "aA!中文")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestStockVNCSource exercises an RFB-to-Session bridge with real
// TigerVNC and x11vnc processes on disposable X servers.
func TestStockVNCSource(t *testing.T) {
	work := os.Getenv("GO_DESKTOP_VNC_LIVE_DIR")
	if work == "" {
		t.Skip("run scripts/vnc-live-smoke.sh to start the owned fixture")
	}
	secret, err := os.ReadFile(filepath.Join(work, "password"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, display, port string }{{"tiger", ":91", "5997"}, {"x11vnc", ":92", "5998"}} {
		t.Run(tc.name, func(t *testing.T) {
			fx := stockVNCFixture{work: work, display: tc.display, address: "127.0.0.1:" + tc.port, password: string(secret)}
			fx.x, err = xgb.NewConnDisplay(tc.display)
			if err != nil {
				t.Fatal(err)
			}
			defer fx.x.Close()
			fx.command(t, "xdotool", "mousemove", "20", "20")
			fx.command(t, "xsetroot", "-solid", "#315e82")
			bridge := fx.connect(t)
			t.Run("first frame", func(t *testing.T) { fx.checkPixels(t, bridge.client, image.Pt(640, 480)) })
			t.Run("changed frame", func(t *testing.T) {
				fx.command(t, "xsetroot", "-solid", "#b95c27")
				fx.checkPixels(t, bridge.client, image.Pt(640, 480))
			})
			t.Run("terminal text and Ctrl+C", func(t *testing.T) { fx.checkText(t, bridge.client) })
			t.Run("pointer clicks drag scroll", func(t *testing.T) { fx.checkPointer(t, bridge.client) })
			t.Run("server resize", func(t *testing.T) {
				cmd := fx.newCommand(t.Context(), "xrandr", "-s", "800x600")
				out, err := cmd.CombinedOutput()
				if err != nil {
					if tc.name != "x11vnc" || !strings.Contains(string(out), "not found") {
						t.Fatalf("server resize: %v: %s", err, out)
					}
					t.Logf("unsupported by this Xvfb: %s; modes: %s", strings.TrimSpace(string(out)), fx.command(t, "xrandr", "-q"))
					return
				}
				fx.checkPixels(t, bridge.client, image.Pt(800, 600))
			})
			t.Run("client resize", func(t *testing.T) {
				supported := bridge.source.IsResizeSupported()
				t.Logf("RFB resize at Session negotiation = %t, current = %t; GDS1 resize = %t", bridge.resize, supported, bridge.client.Features().Has(session.FeatureResize))
				ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
				defer cancel()
				target := image.Pt(640, 480)
				if tc.name == "x11vnc" {
					target = image.Pt(800, 600)
				}
				err := bridge.client.ResizeDesktop(ctx, target)
				if tc.name == "tiger" {
					if err != nil {
						t.Fatalf("TigerVNC client resize: %v", err)
					}
					// Trigger another update after the resize; the window manager can
					// repaint asynchronously as it processes RandR notifications.
					fx.command(t, "xsetroot", "-solid", "#3266a2")
					fx.checkPixels(t, bridge.client, image.Pt(640, 480))
				} else {
					if err == nil || !strings.Contains(err.Error(), "rfb: resize rejected") {
						t.Fatalf("fixed Xvfb should reject the requested size without disconnecting: %v", err)
					}
					t.Logf("fixed Xvfb rejected resize: %v", err)
					fx.command(t, "xsetroot", "-solid", "#354571")
					fx.checkPixels(t, bridge.client, image.Pt(640, 480))
				}
			})
			bridge.client.Close()
			bridge.wait(t)
			t.Run("disconnect releases Shift", func(t *testing.T) {
				bridge := fx.connect(t)
				fx.sendKey(t, bridge.client, 0xffe1, true)
				fx.wait(t, "Shift pressed", func() bool { return fx.shiftDown(t) })
				bridge.client.Close()
				bridge.wait(t)
				fx.wait(t, "Shift released after disconnect", func() bool { return !fx.shiftDown(t) })
			})
			t.Run("clipboard", func(t *testing.T) {
				fx.checkClipboard(t, tc.name == "x11vnc")
			})
			t.Run("wrong password", func(t *testing.T) {
				wrong := "!" + fx.password[1:]
				_, err := fx.dial(t.Context(), wrong)
				if !errors.Is(err, ErrAuthentication) {
					t.Errorf("wrong password: got %v, want ErrAuthentication", err)
				}
			})
			t.Run("server killed", func(t *testing.T) {
				b := fx.connect(t)
				pidFile, err := os.ReadFile(filepath.Join(work, tc.name+".pid"))
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(strings.TrimSpace(string(pidFile)))
				if err != nil {
					t.Fatal(err)
				}
				if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
				select {
				case <-b.client.Done():
				case <-time.After(3 * time.Second):
					t.Fatal("GDS1 client did not see VNC disconnect")
				}
				b.wait(t)
				cause := context.Cause(b.ctx)
				if cause == nil || errors.Is(cause, context.Canceled) || b.client.Err() == nil {
					t.Fatalf("missing disconnect cause: RFB=%v, GDS1=%v", cause, b.client.Err())
				}
				t.Logf("RFB cause=%v, GDS1 client=%v; Source.Run and ServeConn exited", cause, b.client.Err())
			})
		})
	}
}

type stockVNCFixture struct {
	work, display, address, password string
	x                                *xgb.Conn
}

type stockVNCBridge struct {
	ctx    context.Context
	client *session.Client
	source *Source
	resize bool
	done   chan struct{}
}

func (f stockVNCFixture) dial(ctx context.Context, password string) (*Client, error) {
	// Same timeout, RFB options and post-handshake context as RunDesktop.
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var conn net.Conn
	var err error
	for {
		conn, err = (&net.Dialer{}).DialContext(dialCtx, "tcp", f.address)
		if err == nil {
			break
		}
		select {
		case <-dialCtx.Done():
			return nil, err
		case <-time.After(30 * time.Millisecond):
		}
	}
	handshakeClosed := make(chan struct{})
	stop := context.AfterFunc(dialCtx, func() { defer close(handshakeClosed); conn.Close() })
	c, err := Connect(ctx, conn, ClientConfig{
		AllowNone: password == "", VNCPassword: password, TruncateVNCPassword: true,
		EnableClipboard: true, LegacyClipboardUTF8Fallback: true, EnableCursor: true,
		EnableExtendedDesktopSize: true, EnableTypeText: true,
	})
	if !stop() {
		<-handshakeClosed
		err = dialCtx.Err()
	}
	if err != nil {
		conn.Close()
	}
	return c, err
}

func (f stockVNCFixture) connect(t *testing.T) *stockVNCBridge {
	t.Helper()
	c, err := f.dial(t.Context(), f.password)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	source := NewSource(c)
	sourceDone := make(chan struct{})
	go func() { defer close(sourceDone); cancel(source.Run(ctx)) }()
	t.Cleanup(func() { cancel(context.Canceled); <-sourceDone })
	first, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	if _, _, err := source.Snapshot(first); err != nil {
		t.Fatalf("first RFB frame: %v", cmp.Or(context.Cause(ctx), err))
	}
	a, b := net.Pipe()
	bridge := &stockVNCBridge{ctx: ctx, source: source, resize: source.IsResizeSupported(), done: make(chan struct{})}
	server := session.NewServer(source, session.ServerConfig{
		TrustedStream: true, AllowInput: true, AllowClipboard: true, AllowJPEG: true,
		AllowResize: bridge.resize, Hybrid: &session.AdaptiveVideoPolicy{},
	})
	go func() {
		defer close(bridge.done)
		defer a.Close()
		_ = server.ServeConn(ctx, a)
		cancel(context.Canceled)
		<-sourceDone
	}()
	t.Cleanup(func() { b.Close(); bridge.wait(t) })
	bridge.client, err = session.Connect(ctx, b, session.ClientConfig{
		TrustedStream: true, Requested: session.FeatureFrames | session.FeatureInput | session.FeatureTypeText |
			session.FeatureClipboard | session.FeatureResize | session.FeatureCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	return bridge
}

func (b *stockVNCBridge) wait(t *testing.T) {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(3 * time.Second):
		t.Error("bridge goroutines did not exit")
	}
}

func (f stockVNCFixture) newCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+f.display)
	return cmd
}

func (f stockVNCFixture) command(t *testing.T, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	out, err := f.newCommand(ctx, name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return string(out)
}

func (f stockVNCFixture) wait(t *testing.T, description string, check func() bool) {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("timed out waiting for %s", description)
}

func (f stockVNCFixture) checkPixels(t *testing.T, c *session.Client, size image.Point) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	root := xproto.Setup(f.x).DefaultScreen(f.x).Root
	geometry, err := xproto.GetGeometry(f.x, xproto.Drawable(root)).Reply()
	if err != nil || int(geometry.Width) != size.X || int(geometry.Height) != size.Y {
		t.Fatalf("X11 root is not %v: %v, %v", size, geometry, err)
	}
	pos, err := xproto.QueryPointer(f.x, root).Reply()
	if err != nil {
		t.Fatal(err)
	}
	cursor := image.Rect(int(pos.RootX)-16, int(pos.RootY)-16, int(pos.RootX)+32, int(pos.RootY)+32)
	var differing int
	var mismatch image.Rectangle
	for {
		frame, err := c.NextFrame(ctx)
		if err != nil {
			t.Fatalf("no matching %v frame (%d differing pixels at %v, X cursor %v): %v", size, differing, mismatch, cursor, err)
		}
		if frame.Buffer.Bounds().Size() != size {
			continue
		}
		shot, err := xproto.GetImage(f.x, xproto.ImageFormatZPixmap, xproto.Drawable(root), 0, 0, uint16(size.X), uint16(size.Y), ^uint32(0)).Reply()
		if err != nil {
			t.Fatal(err)
		}
		for i := 3; i < len(shot.Data); i += 4 {
			shot.Data[i] = 255
		}
		if bytes.Equal(frame.Buffer.Pix, shot.Data) {
			t.Logf("%v: all %d pixels match X11 root capture (separate cursor)", size, size.X*size.Y)
			return
		}
		differing, mismatch = 0, image.Rectangle{}
		for i := 0; i < len(shot.Data); i += 4 {
			if !bytes.Equal(shot.Data[i:i+4], frame.Buffer.Pix[i:i+4]) {
				differing++
				p := image.Pt(i/4%size.X, i/4/size.X)
				mismatch = mismatch.Union(image.Rectangle{Min: p, Max: p.Add(image.Pt(1, 1))})
			}
		}
		if mismatch.In(cursor) {
			t.Logf("%v: pixels match outside cursor at %v (%d differing pixels)", size, mismatch, differing)
			return
		}
	}
}

func (f stockVNCFixture) sendKey(t *testing.T, c *session.Client, keysym uint32, down bool) {
	t.Helper()
	if err := c.Input(t.Context(), desktop.Event{Kind: desktop.Key, Keysym: keysym, Down: down}); err != nil {
		t.Fatal(err)
	}
}

func (f stockVNCFixture) shiftDown(t *testing.T) bool {
	t.Helper()
	mapping, err := xproto.QueryKeymap(f.x).Reply()
	if err != nil {
		t.Fatal(err)
	}
	setup := xproto.Setup(f.x)
	keys, err := xproto.GetKeyboardMapping(f.x, setup.MinKeycode, byte(int(setup.MaxKeycode)-int(setup.MinKeycode)+1)).Reply()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(keys.Keysyms); i += int(keys.KeysymsPerKeycode) {
		if keys.Keysyms[i] == 0xffe1 {
			code := int(setup.MinKeycode) + i/int(keys.KeysymsPerKeycode)
			return mapping.Keys[code/8]&(1<<uint(code%8)) != 0
		}
	}
	t.Fatal("no Shift_L in X keymap")
	return false
}

func (f stockVNCFixture) checkText(t *testing.T, c *session.Client) {
	work := t.TempDir()
	ready, input := filepath.Join(work, "ready"), filepath.Join(work, "input")
	proc := f.newCommand(t.Context(), "xterm", "-u8", "-fn", "fixed", "-title", "stock-vnc-input", "-e", "sh", "-c",
		`stty raw -echo; touch "$1"; dd bs=1 status=none > "$2"`, "fixture", ready, input)
	proc.Stderr = os.Stderr
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { proc.Process.Kill(); proc.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			state, _ := os.ReadFile(fmt.Sprintf("/proc/%d/wchan", proc.Process.Pid))
			t.Fatalf("xterm PTY reader did not start (PID %d, wchan %s)", proc.Process.Pid, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
	window := strings.Fields(f.command(t, "xdotool", "search", "--onlyvisible", "--name", "^stock-vnc-input$"))
	if len(window) != 1 {
		t.Fatalf("input window not found: %v", window)
	}
	f.command(t, "xdotool", "windowfocus", "--sync", window[0])
	for _, text := range []string{"aA!@#_+", "中文"} {
		if err := c.TypeText(t.Context(), text); err != nil {
			t.Error(err)
		}
	}
	f.sendKey(t, c, 0xffe3, true)
	f.sendKey(t, c, 'c', true)
	f.sendKey(t, c, 'c', false)
	f.sendKey(t, c, 0xffe3, false)
	f.wait(t, "xterm receiving Ctrl+C byte", func() bool { b, _ := os.ReadFile(input); return bytes.Contains(b, []byte{3}) })
	got, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "aA!@#_+中文\x03" {
		t.Errorf("PTY received %q, want %q", got, "aA!@#_+中文\x03")
	} else {
		t.Logf("PTY received %q", got)
	}
	select {
	case err := <-c.InputErrors():
		if err != nil {
			t.Error(err)
		}
	default:
	}
}

func (f stockVNCFixture) checkPointer(t *testing.T, c *session.Client) {
	root := xproto.Setup(f.x).DefaultScreen(f.x).Root
	window, err := xproto.NewWindowId(f.x)
	if err != nil {
		t.Fatal(err)
	}
	const events = xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion
	err = xproto.CreateWindowChecked(f.x, 0, window, root, 0, 0, 640, 480, 0, xproto.WindowClassInputOutput, 0,
		xproto.CwOverrideRedirect|xproto.CwEventMask, []uint32{1, events}).Check()
	if err != nil {
		t.Fatal(err)
	}
	defer xproto.DestroyWindow(f.x, window)
	if err := xproto.MapWindowChecked(f.x, window).Check(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		x, y    int
		buttons uint8
	}{{100, 100, 0}, {100, 100, 1}, {130, 145, 1}, {130, 145, 0}, {130, 145, 4}, {130, 145, 0}, {130, 145, 8}, {130, 145, 0}} {
		if err := c.Input(t.Context(), desktop.Event{Kind: desktop.Pointer, Position: image.Pt(p.x, p.y), Buttons: p.buttons}); err != nil {
			t.Fatal(err)
		}
	}
	var observed []string
	const want = "press1 drag release1 press3 release3 press4 release4"
	f.wait(t, "ordered X11 pointer events", func() bool {
		for {
			event, err := f.x.PollForEvent()
			if err != nil {
				t.Fatal(err)
			}
			if event == nil {
				break
			}
			switch e := event.(type) {
			case xproto.ButtonPressEvent:
				observed = append(observed, fmt.Sprintf("press%d", e.Detail))
			case xproto.ButtonReleaseEvent:
				observed = append(observed, fmt.Sprintf("release%d", e.Detail))
			case xproto.MotionNotifyEvent:
				if e.State&xproto.KeyButMaskButton1 != 0 && e.RootX == 130 && e.RootY == 145 {
					observed = append(observed, "drag")
				}
			}
		}
		return strings.Join(observed, " ") == want
	})
	pos, err := xproto.QueryPointer(f.x, root).Reply()
	if err != nil || pos.RootX != 130 || pos.RootY != 145 || strings.Join(observed, " ") != want {
		t.Fatalf("pointer %v: %v; events %v", pos, err, observed)
	}
	t.Logf("X11 saw %s at (%d,%d)", want, pos.RootX, pos.RootY)
}

func (f stockVNCFixture) checkClipboard(t *testing.T, classic bool) {
	t.Run("from viewer", func(t *testing.T) {
		c := f.connect(t).client
		readArgs := []string{"-o", "-selection", "clipboard"}
		if classic {
			// x11vnc defers creating the X11 selection owner after startup.
			deadline := time.Now().Add(20 * time.Second)
			for {
				log, _ := os.ReadFile(filepath.Join(f.work, "x11vnc.log"))
				if bytes.Contains(log, []byte("created selwin:")) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("x11vnc did not create its selection window")
				}
				time.Sleep(100 * time.Millisecond)
			}
			readArgs = append(readArgs, "-noutf8")
		}
		for _, text := range []string{"from viewer ASCII", "来自客户端 中文"} {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			err := c.SetClipboard(ctx, desktop.ClipboardContent{Text: text})
			cancel()
			if classic && text == "来自客户端 中文" {
				if err == nil || !strings.Contains(err.Error(), "ISO-8859-1") {
					t.Fatalf("classic clipboard did not reject Chinese with an encoding error: %v", err)
				}
				if got := f.command(t, "xclip", readArgs...); got != "from viewer ASCII" {
					t.Fatalf("rejected paste changed X11 clipboard: %q", got)
				}
				if _, err := c.Clipboard(t.Context()); err != nil {
					t.Fatalf("rejected paste closed the session: %v", err)
				}
				return
			}
			if err != nil {
				t.Errorf("send %q: %v", text, err)
				continue
			}
			var got string
			f.wait(t, "X11 clipboard from viewer", func() bool {
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				defer cancel()
				out, err := f.newCommand(ctx, "xclip", readArgs...).Output()
				got = string(out)
				return err == nil && got == text
			})
			if got != text {
				t.Errorf("X11 clipboard got %q want %q", got, text)
			}
		}
	})
	t.Run("from X11", func(t *testing.T) {
		c := f.connect(t).client
		for _, text := range []string{"from X11 ASCII", "来自桌面 中文"} {
			args := []string{"-i", "-selection", "clipboard"}
			if classic {
				// x11vnc polls XA_STRING only. Supply those bytes explicitly;
				// for Chinese this exercises the configured receive-only UTF-8 fallback.
				args = append(args, "-noutf8")
			}
			cmd := f.newCommand(t.Context(), "xclip", args...)
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			var got string
			timeout := 3 * time.Second
			if classic {
				// x11vnc 0.9.16 deliberately suppresses selection sends for 15s
				// after a viewer attaches (xevents.c:check_xevents).
				timeout = 20 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			for ctx.Err() == nil {
				snap, err := c.Clipboard(ctx)
				got = snap.Content.Text
				if err != nil || got == text {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			cancel()
			if got != text {
				t.Errorf("viewer clipboard got %q want %q", got, text)
			}
		}
	})
	t.Run("over limit", func(t *testing.T) {
		c := f.connect(t).client
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		if err := c.SetClipboard(ctx, desktop.ClipboardContent{Text: strings.Repeat("x", (1<<20)+1)}); err == nil || !strings.Contains(err.Error(), desktop.ErrInvalidClipboard.Error()) {
			t.Errorf("oversized RFB clipboard: got %v, want an explicit size rejection", err)
		} else {
			t.Logf("oversized clipboard rejected: %v", err)
		}
		if _, err := c.Clipboard(ctx); err != nil {
			t.Errorf("bridge lost after large clipboard: %v", err)
		}
	})
}
