//go:build linux

package integration_test

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
	"image"
	"image/png"
)

func TestStockFreeRDPRemoteApp(t *testing.T) {
	bin := os.Getenv("GO_DESKTOP_TEST_FREERDP")
	if bin == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("requires owned X11 fixture and explicit stock FreeRDP binary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	meta := desktop.Target{Ref: desktop.TargetRef{Kind: desktop.TargetWindow, ID: "rail-fixture", Generation: 1}, Title: "Go Desktop RAIL Fixture", PixelSize: image.Pt(640, 360), Input: desktop.TargetInputCapabilities{Pointer: true, Keys: true}, InputScope: desktop.InputScopeWindow}
	p := &routedProviderFixture{targets: []desktop.Target{meta}, colors: map[desktop.TargetRef][3]byte{meta.Ref: {240, 20, 40}}, opened: make(chan *routedDesktopFixture, 1)}
	router, e := engine.NewTargetRouter(p, func(_ context.Context, identity string, _ desktop.TargetRef) (engine.TargetGrant, error) {
		if identity != "fixture" {
			return engine.TargetGrant{}, desktop.ErrTargetDenied
		}
		return engine.TargetGrant{Target: meta.Ref, AllowInput: true}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	tlsCfg, pin := cert(t)
	srv, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, AllowInput: true, RemoteApp: &server.RemoteAppConfig{Alias: "||fixture"},
		Authorize: func(_ context.Context, ci *server.ConnInfo) error {
			if ci.User != "fixture" || ci.Password != "rail-fixture" {
				return fmt.Errorf("rejected credentials")
			}
			return nil
		},
		Targets: &server.TargetRouting{Connector: router, Principal: func(_ context.Context, ci *server.ConnInfo) (string, desktop.TargetRef, error) {
			return ci.User, desktop.TargetRef{}, nil
		}}})
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, e := ln.Accept()
		if e == nil {
			stop := context.AfterFunc(ctx, func() { c.Close() })
			defer stop()
			e = srv.ServeConn(ctx, c)
		}
		done <- e
	}()
	c, e := xgb.NewConn()
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	root := xproto.Setup(c).DefaultScreen(c).Root
	// Dummy Xorg has no window manager. Create standard EWMH/ICCCM atoms
	// ordinarily provided by a window manager, without altering the client.
	var supported []byte
	var supportedAtom xproto.Atom
	for _, name := range []string{"UTF8_STRING", "WM_DELETE_WINDOW", "WM_PROTOCOLS", "_MOTIF_WM_HINTS", "_NET_CURRENT_DESKTOP", "_NET_MOVERESIZE_WINDOW", "_NET_NUMBER_OF_DESKTOPS", "_NET_SUPPORTED", "_NET_SUPPORTING_WM_CHECK", "_NET_WM_ACTION_CHANGE_DESKTOP", "_NET_WM_ACTION_CLOSE", "_NET_WM_ACTION_FULLSCREEN", "_NET_WM_ACTION_MAXIMIZE_HORZ", "_NET_WM_ACTION_MAXIMIZE_VERT", "_NET_WM_ACTION_MINIMIZE", "_NET_WM_ACTION_MOVE", "_NET_WM_ACTION_RESIZE", "_NET_WM_ALLOWED_ACTIONS", "_NET_WM_FULLSCREEN_MONITORS", "_NET_WM_ICON", "_NET_WM_MOVERESIZE", "_NET_WM_NAME", "_NET_WM_PID", "_NET_WM_STATE", "_NET_WM_STATE_ABOVE", "_NET_WM_STATE_BELOW", "_NET_WM_STATE_DEMANDS_ATTENTION", "_NET_WM_STATE_FULLSCREEN", "_NET_WM_STATE_HIDDEN", "_NET_WM_STATE_MAXIMIZED_HORZ", "_NET_WM_STATE_MAXIMIZED_VERT", "_NET_WM_STATE_MODAL", "_NET_WM_STATE_SHADED", "_NET_WM_STATE_SKIP_PAGER", "_NET_WM_STATE_SKIP_TASKBAR", "_NET_WM_STATE_STICKY", "_NET_WM_WINDOW_TYPE", "_NET_WM_WINDOW_TYPE_DIALOG", "_NET_WM_WINDOW_TYPE_DROPDOWN_MENU", "_NET_WM_WINDOW_TYPE_NORMAL", "_NET_WM_WINDOW_TYPE_POPUP", "_NET_WM_WINDOW_TYPE_POPUP_MENU", "_NET_WM_WINDOW_TYPE_UTILITY", "_NET_WORKAREA", "_XWAYLAND_MAY_GRAB_KEYBOARD"} {
		r, e := xproto.InternAtom(c, false, uint16(len(name)), name).Reply()
		if e != nil {
			t.Fatal(e)
		}
		if name == "_NET_SUPPORTED" {
			supportedAtom = r.Atom
		}
		supported = binary.LittleEndian.AppendUint32(supported, uint32(r.Atom))
	}
	if e := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, root, supportedAtom, xproto.AtomAtom, 32, uint32(len(supported)/4), supported).Check(); e != nil {
		t.Fatal(e)
	}
	cmd := exec.CommandContext(ctx, bin, "/v:"+ln.Addr().String(), "/u:fixture", "/p:rail-fixture", "/sec:tls", "/cert:fingerprint:sha256:"+pin, "/app:program:||fixture,hidef:off", "-gfx", "/log-level:DEBUG")
	logPath := t.TempDir() + "/freerdp.log"
	log, e := os.Create(logPath)
	if e != nil {
		t.Fatal(e)
	}
	defer log.Close()
	temp := t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+temp, "XDG_CONFIG_HOME="+temp, "XDG_DATA_HOME="+temp, "XDG_CACHE_HOME="+temp)
	cmd.Stdout = log
	cmd.Stderr = log
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		cancel()
		cmd.Wait()
		b, _ := os.ReadFile(logPath)
		if t.Failed() {
			t.Logf("FreeRDP:\n%s", b)
		}
	}()
	seen := map[string]bool{}
	for {
		select {
		case e := <-done:
			t.Fatalf("RemoteApp ended prematurely: %v", e)
		case <-ctx.Done():
			t.Fatal("no exact RemoteApp window pixels")
		case <-time.After(50 * time.Millisecond):
		}
		var descend func(xproto.Window, int) []xproto.Window
		descend = func(id xproto.Window, depth int) []xproto.Window {
			if depth > 4 {
				return nil
			}
			tree, e := xproto.QueryTree(c, id).Reply()
			if e != nil {
				return nil
			}
			out := append([]xproto.Window(nil), tree.Children...)
			for _, child := range tree.Children {
				out = append(out, descend(child, depth+1)...)
			}
			return out
		}
		for _, id := range descend(root, 0) {
			prop, e := xproto.GetProperty(c, false, id, xproto.AtomWmName, xproto.AtomAny, 0, 1024).Reply()
			if e != nil || prop == nil {
				continue
			}
			netName, _ := xproto.InternAtom(c, false, 12, "_NET_WM_NAME").Reply()
			alt, _ := xproto.GetProperty(c, false, id, netName.Atom, xproto.AtomAny, 0, 1024).Reply()
			title := string(prop.Value)
			if alt != nil {
				title += " " + string(alt.Value)
			}
			g, _ := xproto.GetGeometry(c, xproto.Drawable(id)).Reply()
			if g == nil {
				continue
			}
			var sample []byte
			if g.Width > 100 && g.Height > 100 {
				im, _ := xproto.GetImage(c, xproto.ImageFormatZPixmap, xproto.Drawable(id), 100, 100, 1, 1, ^uint32(0)).Reply()
				if im != nil {
					sample = im.Data
				}
			}
			key := fmt.Sprintf("%x %q %dx%d %v", id, title, g.Width, g.Height, sample)
			if !seen[key] {
				t.Logf("window %s", key)
				seen[key] = true
			}
			if !strings.Contains(title, "Go Desktop RAIL Fixture") {
				continue
			}
			geo, e := xproto.GetGeometry(c, xproto.Drawable(id)).Reply()
			if e != nil || geo.Width != 640 || geo.Height != 360 {
				continue
			}
			img, e := xproto.GetImage(c, xproto.ImageFormatZPixmap, xproto.Drawable(id), 100, 100, 1, 1, ^uint32(0)).Reply()
			if e == nil && len(img.Data) >= 3 && img.Data[0] == 40 && img.Data[1] == 20 && img.Data[2] == 240 {
				t.Logf("stock FreeRDP /app created standalone native window %#x titled %q, geometry %dx%d and exact BGR pixels %v", id, prop.Value, geo.Width, geo.Height, img.Data[:3])
				var source *routedDesktopFixture
				select {
				case source = <-p.opened:
				case <-ctx.Done():
					t.Fatal("no authorized target source")
				}
				if e := xtest.Init(c); e != nil {
					t.Fatal(e)
				}
				if e := xproto.SetInputFocusChecked(c, xproto.InputFocusParent, id, xproto.TimeCurrentTime).Check(); e != nil {
					t.Fatal(e)
				}
				if e := xtest.FakeInputChecked(c, xproto.MotionNotify, 0, 0, root, 100, 100, 0).Check(); e != nil {
					t.Fatal(e)
				}
				if e := xtest.FakeInputChecked(c, xproto.ButtonPress, 1, 0, root, 0, 0, 0).Check(); e != nil {
					t.Fatal(e)
				}
				if e := xtest.FakeInputChecked(c, xproto.ButtonRelease, 1, 0, root, 0, 0, 0).Check(); e != nil {
					t.Fatal(e)
				}
				if e := xtest.FakeInputChecked(c, xproto.KeyPress, 38, 0, root, 0, 0, 0).Check(); e != nil {
					t.Fatal(e)
				}
				if e := xtest.FakeInputChecked(c, xproto.KeyRelease, 38, 0, root, 0, 0, 0).Check(); e != nil {
					t.Fatal(e)
				}
				var keyDown, keyUp, buttonDown, buttonUp bool
				for !keyDown || !keyUp || !buttonDown || !buttonUp {
					select {
					case ev := <-source.Events():
						t.Logf("target input %#v", ev)
						if ev.Kind == desktop.Key && ev.Keysym == 0x61 {
							if ev.Down {
								keyDown = true
							} else if keyDown {
								keyUp = true
							}
						}
						if ev.Kind == desktop.Pointer && ev.Position == image.Pt(100, 100) {
							if ev.Buttons == 1 {
								buttonDown = true
							} else if buttonDown && ev.Buttons == 0 {
								buttonUp = true
							}
						}
					case <-ctx.Done():
						t.Fatal("stock RemoteApp input not routed")
					}
				}
				if e := source.Publish(pattern([3]byte{19, 111, 99})); e != nil {
					t.Fatal(e)
				}
				for {
					im, e := xproto.GetImage(c, xproto.ImageFormatZPixmap, xproto.Drawable(id), 100, 100, 1, 1, ^uint32(0)).Reply()
					if e == nil && len(im.Data) >= 3 && im.Data[0] == 99 && im.Data[1] == 111 && im.Data[2] == 19 {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal("no second exact RemoteApp frame")
					case <-time.After(30 * time.Millisecond):
					}
				}
				if path := os.Getenv("GO_DESKTOP_TEST_RAIL_PNG"); path != "" {
					full, e := xproto.GetImage(c, xproto.ImageFormatZPixmap, xproto.Drawable(id), 0, 0, 640, 360, ^uint32(0)).Reply()
					if e != nil || len(full.Data) != 640*360*4 {
						t.Fatalf("screenshot %v", e)
					}
					picture := image.NewRGBA(image.Rect(0, 0, 640, 360))
					for i := 0; i < len(full.Data); i += 4 {
						picture.Pix[i], picture.Pix[i+1], picture.Pix[i+2], picture.Pix[i+3] = full.Data[i+2], full.Data[i+1], full.Data[i], 255
					}
					out, e := os.Create(path)
					if e != nil {
						t.Fatal(e)
					}
					e = png.Encode(out, picture)
					closeErr := out.Close()
					if e != nil || closeErr != nil {
						t.Fatalf("PNG %v %v", e, closeErr)
					}
				}
				t.Log("second exact frame plus key and button press/release verified")
				return
			}
		}
	}
}
