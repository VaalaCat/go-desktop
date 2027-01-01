//go:build linux && !android

package gtkdesk

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"image"
	"image/png"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

//go:embed gtk-interaction.py
var gtkFixture []byte

type Peer struct {
	Next  func(context.Context) (*frame.Buffer, error)
	Input func(context.Context, desktop.Event) error
	Close func()
}
type Open func(context.Context, desktop.Desktop, net.Conn, net.Conn) (Peer, error)

type Report struct {
	Protocol           string
	Link               string
	Inputs             []float64
	ExactMarkerCount   int
	FinalExact         bool
	DownBytes, UpBytes int64
	Retries            int64
}

// Run drives a real GTK TextView, scroll events and a draggable overlay
// through the native X11 backend and a caller-supplied protocol peer.
// Never run against a user's desktop.
func Run(t *testing.T, protocol string, open Open) {
	t.Helper()
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("explicitly owned X11 fixture required")
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("GTK fixture python unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	work := t.TempDir()
	script := filepath.Join(work, "gtk-interaction.py")
	if err := os.WriteFile(script, gtkFixture, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", script, filepath.Join(runtime.GOROOT(), "src", "image", "testdata", "video-001.jpeg"))
	cmd.Env = append(os.Environ(), "DISPLAY="+display, "GDK_BACKEND=x11", "HOME="+work, "XDG_CONFIG_HOME="+work, "XDG_CACHE_HOME="+work, "DBUS_SESSION_BUS_ADDRESS=disabled:")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	x, err := xgb.NewConnDisplay(display)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	var win xproto.Window
	for win == 0 {
		tree, err := xproto.QueryTree(x, root).Reply()
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range tree.Children {
			p, err := xproto.GetProperty(x, false, w, xproto.AtomWmName, xproto.AtomAny, 0, 256).Reply()
			if err == nil && p != nil && strings.Contains(string(p.Value), "go-desktop owned GTK interaction") {
				// GTK can publish WM_NAME while the window is still unmapped.
				// XSetInputFocus would fail with BadMatch until it is viewable.
				attrs, err := xproto.GetWindowAttributes(x, w).Reply()
				if err == nil && attrs != nil && attrs.MapState == xproto.MapStateViewable {
					win = w
					break
				}
			}
		}
		if win == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("GTK window not mapped")
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	if err := xproto.SetInputFocusChecked(x, xproto.InputFocusParent, win, 0).Check(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	d, err := x11.NewProvider(x11.Options{Display: display, FPS: 30, AllowInput: true}).Open(ctx, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	mode := os.Getenv("GO_DESKTOP_GTK_LINK")
	down, up := testlink.Profile{}, testlink.Profile{}
	switch mode {
	case "", "lan":
		mode = "lan"
	case "weak":
		down = testlink.Profile{BitsPerSecond: 1_000_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
		up = testlink.Profile{BitsPerSecond: 256_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
	case "loss":
		down = testlink.Profile{BitsPerSecond: 2_000_000, Delay: 150 * time.Millisecond, Jitter: 30 * time.Millisecond, LossPermille: 30, RetryDelay: 350 * time.Millisecond}
		up = testlink.Profile{BitsPerSecond: 512_000, Delay: 150 * time.Millisecond, Jitter: 30 * time.Millisecond, LossPermille: 30}
	default:
		t.Fatal("unknown link profile", mode)
	}
	a, b, link := testlink.Pair(ctx, down, up)
	defer link.Close()
	peer, err := open(ctx, d, a, b)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	type sample struct {
		n      int
		exact  bool
		at     time.Time
		pixels *frame.Buffer
		err    error
	}
	received := make(chan sample, 32)
	go func() {
		last := -1
		for {
			canvas, e := peer.Next(ctx)
			if e != nil {
				select {
				case received <- sample{err: e}:
				case <-ctx.Done():
				}
				return
			}
			if canvas == nil || canvas.Width < 800 || canvas.Height < 600 {
				continue
			}
			p := canvas.Row(12, 12, 1)
			index, dist := -1, math.MaxFloat64
			for i := 0; i <= 9; i++ {
				r, g, b := (i*37+40)%256, (i*73+50)%256, (i*109+60)%256
				x, y, z := float64(int(p[2])-r), float64(int(p[1])-g), float64(int(p[0])-b)
				if q := x*x + y*y + z*z; q < dist {
					index, dist = i, q
				}
			}
			if dist > 225 {
				continue
			}
			if index > last || index == 9 {
				last = max(last, index)
				s := sample{n: index, exact: dist == 0, at: time.Now()}
				if index == 9 {
					actual, _, e := d.Snapshot(ctx)
					if e == nil && actual.Buffer != nil && bytes.Equal(canvas.Pix, actual.Buffer.Pix) {
						s.pixels = canvas.Clone()
					}
				}
				select {
				case received <- s:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	wait := func(n int, final bool) sample {
		t.Helper()
		for {
			select {
			case s := <-received:
				if s.err != nil {
					t.Fatal(s.err)
				}
				if s.n == n && (!final || s.pixels != nil) {
					return s
				}
			case <-ctx.Done():
				t.Fatalf("GTK event %d not visible", n)
			}
		}
	}
	wait(0, false)
	report := Report{Protocol: protocol, Link: mode}
	var finalPixels *frame.Buffer
	do := func(n int, events ...desktop.Event) {
		t.Helper()
		start := time.Now()
		for _, ev := range events {
			if err := peer.Input(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		s := wait(n, false)
		report.Inputs = append(report.Inputs, float64(s.at.Sub(start))/float64(time.Millisecond))
		if s.exact {
			report.ExactMarkerCount++
		}
		if s.pixels != nil {
			finalPixels = s.pixels
		}
	}
	for i := 0; i < 3; i++ {
		key := uint32('a' + i)
		do(i+1, desktop.Event{Kind: desktop.Key, Keysym: key, Down: true}, desktop.Event{Kind: desktop.Key, Keysym: key})
	}
	for i := 0; i < 3; i++ {
		p := image.Pt(160, 210)
		do(i+4, desktop.Event{Kind: desktop.Pointer, Position: p, Buttons: 16}, desktop.Event{Kind: desktop.Pointer, Position: p})
	}
	for i := 0; i < 3; i++ {
		p := image.Pt(500+20*i, 200+20*i)
		q := p.Add(image.Pt(60, 40))
		do(i+7, desktop.Event{Kind: desktop.Pointer, Position: p, Buttons: 1}, desktop.Event{Kind: desktop.Pointer, Position: q, Buttons: 1}, desktop.Event{Kind: desktop.Pointer, Position: q})
	}
	if finalPixels == nil {
		finalPixels = wait(9, true).pixels
	}
	exact := finalPixels
	f, _, err := d.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	report.FinalExact = bytes.Equal(f.Buffer.Pix, exact.Pix)
	if !report.FinalExact {
		t.Fatal("final decoded pixels differ from native capture")
	}
	report.DownBytes, report.UpBytes = link.Bytes()
	report.Retries, _ = link.Retries()
	jsonReport, _ := json.Marshal(report)
	t.Log(string(jsonReport))
	if path := os.Getenv("GO_DESKTOP_GTK_SCREENSHOT"); path != "" {
		img := image.NewRGBA(exact.Bounds())
		for y := 0; y < exact.Height; y++ {
			frame.SwapRedBlue(img.Pix[img.PixOffset(0, y):], exact.Row(y, 0, exact.Width), true)
		}
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(out, img); err != nil {
			out.Close()
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
