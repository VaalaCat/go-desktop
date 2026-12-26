//go:build linux && !android

package x11_test

import (
	"context"
	"errors"
	"image"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

func TestOwnedX11IndependentWindowTargets(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("isolated X server required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	r := xproto.Setup(c).DefaultScreen(c)
	events := uint32(xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion)
	create := func(w xproto.Window, x, y int16, col uint32, title string) {
		t.Helper()
		if e := xproto.CreateWindowChecked(c, r.RootDepth, w, r.Root, x, y, 120, 90, 0, xproto.WindowClassInputOutput, r.RootVisual, xproto.CwBackPixel|xproto.CwEventMask, []uint32{col, events}).Check(); e != nil {
			t.Fatal(e)
		}
		if e := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check(); e != nil {
			t.Fatal(e)
		}
		if e := xproto.MapWindowChecked(c, w).Check(); e != nil {
			t.Fatal(e)
		}
	}
	a, _ := xproto.NewWindowId(c)
	b, _ := xproto.NewWindowId(c)
	human, _ := xproto.NewWindowId(c)
	create(a, 20, 20, 0x112233, "gd-target-A")
	create(b, 180, 20, 0x445566, "gd-target-B")
	create(human, 350, 20, 0x778899, "gd-human")
	if e = xproto.SetInputFocusChecked(c, xproto.InputFocusParent, human, xproto.TimeCurrentTime).Check(); e != nil {
		t.Fatal(e)
	}
	if e = xproto.WarpPointerChecked(c, 0, r.Root, 0, 0, 0, 0, 390, 60).Check(); e != nil {
		t.Fatal(e)
	}
	if e = xtest.Init(c); e != nil {
		t.Fatal(e)
	}
	focusBefore, _ := xproto.GetInputFocus(c).Reply()
	pointerBefore, _ := xproto.QueryPointer(c, r.Root).Reply()
	p := x11.NewProvider(x11.Options{Display: display, AllowInput: true, FPS: 60, SafetyRefresh: 100 * time.Millisecond})
	defer p.CloseTargets()
	list, e := p.ListTargets(ctx)
	if e != nil {
		t.Fatal(e)
	}
	find := func(list []desktop.Target, title string) (out desktop.Target) {
		t.Helper()
		for _, v := range list {
			if v.Title == title {
				return v
			}
		}
		t.Fatalf("target %s missing: %+v", title, list)
		return
	}
	at, bt := find(list, "gd-target-A"), find(list, "gd-target-B")
	if at.AppID == "" || at.AppID != bt.AppID {
		t.Fatalf("same X client sibling grouping: %+v %+v", at, bt)
	}
	router, e := engine.NewTargetRouter(p, func(_ context.Context, identity string, _ desktop.TargetRef) (engine.TargetGrant, error) {
		switch identity {
		case "A":
			return engine.TargetGrant{Target: at.Ref, AllowInput: true}, nil
		case "B":
			return engine.TargetGrant{Target: bt.Ref, AllowInput: true}, nil
		}
		return engine.TargetGrant{}, desktop.ErrTargetDenied
	})
	if e != nil {
		t.Fatal(e)
	}
	sa, e := router.OpenAuthenticated(ctx, "A", at.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer sa.Close()
	sb, e := router.OpenAuthenticated(ctx, "B", bt.Ref)
	if e != nil {
		t.Fatal(e)
	}
	defer sb.Close()
	checkPixel := func(s desktop.Source, col uint32) (frame.Frame, error) {
		t.Helper()
		f, _, e := s.Snapshot(ctx)
		if e != nil {
			return f, e
		}
		p := f.Buffer.Row(40, 40, 1)
		if p[0] != byte(col) || p[1] != byte(col>>8) || p[2] != byte(col>>16) {
			t.Fatalf("wrong window pixel %x, want BGR %x", p, col)
		}
		return f, nil
	}
	if _, e = checkPixel(sa, 0x112233); e != nil {
		t.Fatal(e)
	}
	if _, e = checkPixel(sb, 0x445566); e != nil {
		t.Fatal(e)
	}
	// Cover A with a different app's window; true window pixmap must retain
	// A, not read human's screen pixels. Update A while fully obscured.
	if e = xproto.ConfigureWindowChecked(c, human, xproto.ConfigWindowX|xproto.ConfigWindowY, []uint32{20, 20}).Check(); e != nil {
		t.Fatal(e)
	}
	if e = xproto.ConfigureWindowChecked(c, human, xproto.ConfigWindowStackMode, []uint32{xproto.StackModeAbove}).Check(); e != nil {
		t.Fatal(e)
	}
	if e = xproto.WarpPointerChecked(c, 0, r.Root, 0, 0, 0, 0, 60, 60).Check(); e != nil {
		t.Fatal(e)
	}
	pointerBefore, _ = xproto.QueryPointer(c, r.Root).Reply()
	first, _, _ := sa.Snapshot(ctx)
	if e = xproto.ChangeWindowAttributesChecked(c, a, xproto.CwBackPixel, []uint32{0x18395a}).Check(); e != nil {
		t.Fatal(e)
	}
	if e = xproto.ClearAreaChecked(c, false, a, 0, 0, 0, 0).Check(); e != nil {
		t.Fatal(e)
	}
	if _, _, e = desktop.WaitNextPixels(ctx, sa, first.Sequence); e != nil {
		t.Fatal("occluded frame did not change", e)
	}
	if _, e = checkPixel(sa, 0x18395a); e != nil {
		t.Fatal(e)
	}
	if _, e = checkPixel(sb, 0x445566); e != nil {
		t.Fatal(e)
	}
	// Run pointer+keyboard events on two same-process sibling windows while
	// actual XTEST keyboard input reaches the real foreground window.
	var keycode xproto.Keycode
	setup := xproto.Setup(c)
	n := int(setup.MaxKeycode) - int(setup.MinKeycode) + 1
	m, e := xproto.GetKeyboardMapping(c, setup.MinKeycode, byte(n)).Reply()
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < n; i++ {
		if m.Keysyms[i*int(m.KeysymsPerKeycode)] == 'z' {
			keycode = xproto.Keycode(int(setup.MinKeycode) + i)
			break
		}
	}
	if keycode == 0 {
		t.Fatal("fixture keycode")
	}
	for _, v := range []struct {
		s   *engine.BoundTarget
		k   uint32
		pos image.Point
	}{{sa, 'a', image.Pt(13, 17)}, {sb, 'b', image.Pt(30, 31)}} {
		if e = v.s.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: v.pos, Buttons: 1}); e != nil {
			t.Fatal(e)
		}
		if e = v.s.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: v.k, Down: true}); e != nil {
			t.Fatal(e)
		}
		if e = xtest.FakeInputChecked(c, xproto.KeyPress, byte(keycode), 0, r.Root, 0, 0, 0).Check(); e != nil {
			t.Fatal(e)
		}
		if e = xtest.FakeInputChecked(c, xproto.KeyRelease, byte(keycode), 0, r.Root, 0, 0, 0).Check(); e != nil {
			t.Fatal(e)
		}
		if e = v.s.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: v.k}); e != nil {
			t.Fatal(e)
		}
		if e = v.s.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: v.pos}); e != nil {
			t.Fatal(e)
		}
	}
	focusAfter, _ := xproto.GetInputFocus(c).Reply()
	pointerAfter, _ := xproto.QueryPointer(c, r.Root).Reply()
	if focusAfter.Focus != focusBefore.Focus || pointerAfter.RootX != pointerBefore.RootX || pointerAfter.RootY != pointerBefore.RootY {
		t.Fatal("human pointer or focus changed")
	}
	count := map[xproto.Window]int{}
	click := map[xproto.Window]image.Point{}
	for {
		ev, err := c.PollForEvent()
		if err != nil {
			t.Fatal(err)
		}
		if ev == nil {
			break
		}
		switch v := ev.(type) {
		case xproto.KeyPressEvent:
			count[v.Event]++
		case xproto.ButtonPressEvent:
			click[v.Event] = image.Pt(int(v.EventX), int(v.EventY))
		}
	}
	if count[a] != 1 || count[b] != 1 || count[human] != 2 || click[a] != image.Pt(13, 17) || click[b] != image.Pt(30, 31) {
		t.Fatalf("input delivered to wrong surface: keys=%v clicks=%v", count, click)
	}
	t.Log("occluded window pixels exact; two addressed same-client sibling windows received independent key and pointer events while real XTEST reached foreground; cursor/focus unchanged")
	// Resize B: capture follows, old raw input mapping must refuse.
	if e = xproto.ConfigureWindowChecked(c, b, xproto.ConfigWindowWidth|xproto.ConfigWindowHeight, []uint32{140, 100}).Check(); e != nil {
		t.Fatal(e)
	}
	for {
		f, ch, e := sb.Snapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if f.Buffer.Bounds().Size() == image.Pt(140, 100) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ch:
		}
	}
	if e = sb.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(10, 10)}); !errors.Is(e, desktop.ErrStaleInputGeometry) {
		t.Fatalf("resize input %v", e)
	}
	// Reuse the exact original XID deliberately. The old reference must
	// invalidate; do not transfer old bindings or input to replacement.
	if e = xproto.DestroyWindowChecked(c, a).Check(); e != nil {
		t.Fatal(e)
	}
	create(a, 20, 20, 0x102030, "gd-replacement")
	if e = sa.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'q', Down: true}); e == nil {
		t.Fatal("closed/reused target accepted input")
	}
	if _, _, e = sa.Snapshot(ctx); e == nil {
		t.Fatal("old capture still active after destroyed target")
	}
	if _, e = p.OpenTarget(ctx, at.Ref); !errors.Is(e, desktop.ErrTargetUnavailable) {
		t.Fatalf("old target reused: %v", e)
	}
	list, e = p.ListTargets(ctx)
	if e != nil {
		t.Fatal(e)
	}
	replacement := find(list, "gd-replacement")
	if replacement.Ref == at.Ref {
		t.Fatal("new target reused old identity")
	}
	if _, e = router.OpenAuthenticated(ctx, "A", replacement.Ref); !errors.Is(e, desktop.ErrTargetDenied) {
		t.Fatal("fresh incarnation not reauthorized")
	}
	t.Log("resized source refused stale raw input; XID recreation invalidated prior source and rights")
}

func TestOwnedX11AuthenticatedTargetProtocols(t *testing.T) {
	display := os.Getenv("GO_DESKTOP_TEST_X11_DISPLAY")
	if display == "" || os.Getenv("GO_DESKTOP_TEST_X11_OWNED") != "1" {
		t.Skip("isolated X server required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, e := xgb.NewConnDisplay(display)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	r := xproto.Setup(c).DefaultScreen(c)
	events := uint32(xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease)
	create := func(x int16, col uint32, title string) xproto.Window {
		t.Helper()
		w, _ := xproto.NewWindowId(c)
		if e := xproto.CreateWindowChecked(c, r.RootDepth, w, r.Root, x, 20, 120, 90, 0, xproto.WindowClassInputOutput, r.RootVisual, xproto.CwBackPixel|xproto.CwEventMask, []uint32{col, events}).Check(); e != nil {
			t.Fatal(e)
		}
		if e := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check(); e != nil {
			t.Fatal(e)
		}
		if e := xproto.MapWindowChecked(c, w).Check(); e != nil {
			t.Fatal(e)
		}
		return w
	}
	a, b := create(20, 0x193a5b, "route-A"), create(180, 0x264768, "route-B")
	p := x11.NewProvider(x11.Options{Display: display, AllowInput: true, FPS: 60})
	defer p.CloseTargets()
	list, e := p.ListTargets(ctx)
	if e != nil {
		t.Fatal(e)
	}
	refs := map[string]desktop.TargetRef{}
	for _, target := range list {
		if target.Title == "route-A" {
			refs["alice"] = target.Ref
		}
		if target.Title == "route-B" {
			refs["bob"] = target.Ref
		}
	}
	var policies atomic.Int32
	router, e := engine.NewTargetRouter(p, func(_ context.Context, principal string, _ desktop.TargetRef) (engine.TargetGrant, error) {
		policies.Add(1)
		ref, ok := refs[principal]
		if !ok {
			return engine.TargetGrant{}, desktop.ErrTargetDenied
		}
		return engine.TargetGrant{Target: ref, AllowInput: true}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	servers, e := rfb.NewTargetServer(router, rfb.ServerConfig{AllowClipboard: true, AllowResize: true}, []rfb.VNCPrincipal{{Identity: "alice", Password: "alpha1"}, {Identity: "bob", Password: "beta2"}})
	if e != nil {
		t.Fatal(e)
	}
	openVNC := func(password string) (*rfb.Client, chan error, error) {
		left, right := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- servers.ServeConn(ctx, left) }()
		client, e := rfb.Connect(ctx, right, rfb.ClientConfig{VNCPassword: password, EnableClipboard: true, EnableTypeText: true})
		if e != nil {
			_ = right.Close()
		}
		return client, done, e
	}
	if _, done, e := openVNC("wrong"); !errors.Is(e, rfb.ErrAuthentication) {
		t.Fatal("wrong VNC password", e)
	} else {
		<-done
	}
	if policies.Load() != 0 {
		t.Fatal("unauthenticated VNC called target policy")
	}
	va, da, e := openVNC("alpha1")
	if e != nil {
		t.Fatal(e)
	}
	defer va.Close()
	vb, db, e := openVNC("beta2")
	if e != nil {
		t.Fatal(e)
	}
	defer vb.Close()
	check := func(buf *frame.Buffer, col uint32) {
		t.Helper()
		p := buf.Row(40, 40, 1)
		if p[0] != byte(col) || p[1] != byte(col>>8) || p[2] != byte(col>>16) {
			t.Fatalf("wrong target pixels %v", p)
		}
	}
	for _, x := range []struct {
		c   *rfb.Client
		col uint32
		key uint32
	}{{va, 0x193a5b, 'a'}, {vb, 0x264768, 'b'}} {
		if e = x.c.Request(image.Rect(0, 0, 120, 90), false); e != nil {
			t.Fatal(e)
		}
		f, e := x.c.ReadUpdate()
		if e != nil {
			t.Fatal(e)
		}
		check(f.Buffer, x.col)
		if e = x.c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: x.key, Down: true}); e != nil {
			t.Fatal(e)
		}
		if e = x.c.SendInput(desktop.Event{Kind: desktop.Key, Keysym: x.key}); e != nil {
			t.Fatal(e)
		}
		// Request and read a subsequent update to observe server processing.
		if e = x.c.Request(image.Rect(0, 0, 120, 90), false); e != nil {
			t.Fatal(e)
		}
		if _, e = x.c.ReadUpdate(); e != nil {
			t.Fatal(e)
		}
	}
	// A second protocol cannot claim the same window across one shared router.
	l, rconn := net.Pipe()
	busy := make(chan error, 1)
	go func() {
		busy <- native.ServeAuthenticatedTarget(ctx, l, router, "alice", refs["alice"], native.ServerConfig{TrustedStream: true, AllowInput: true})
	}()
	if _, e = native.Connect(ctx, rconn, native.ClientConfig{TrustedStream: true}); e == nil {
		t.Fatal("cross-protocol target lease was bypassed")
	}
	_ = rconn.Close()
	if e = <-busy; !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	_ = va.Close()
	_ = vb.Close()
	<-da
	<-db
	openNative := func(identity string) (*native.Client, chan error) {
		t.Helper()
		l, r := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- native.ServeAuthenticatedTarget(ctx, l, router, identity, refs[identity], native.ServerConfig{TrustedStream: true, AllowInput: true, AllowClipboard: true, AllowDisplayManagement: true, AllowResize: true})
		}()
		client, e := native.Connect(ctx, r, native.ClientConfig{TrustedStream: true, Requested: native.FeatureFrames | native.FeatureInput | native.FeatureClipboard | native.FeatureDisplayManagement | native.FeatureResize | native.FeaturePhysicalKeys | native.FeatureTypeText})
		if e != nil {
			t.Fatal(e)
		}
		return client, done
	}
	na, dna := openNative("alice")
	defer na.Close()
	nb, dnb := openNative("bob")
	defer nb.Close()
	for _, x := range []struct {
		c   *native.Client
		col uint32
		key uint32
	}{{na, 0x193a5b, 'c'}, {nb, 0x264768, 'd'}} {
		if x.c.Features().Has(native.FeatureClipboard) || x.c.Features().Has(native.FeatureResize) || x.c.Features().Has(native.FeatureDisplayManagement) || x.c.Features().Has(native.FeaturePhysicalKeys) || x.c.Features().Has(native.FeatureTypeText) {
			t.Fatalf("ungranted features %x", x.c.Features())
		}
		f, e := x.c.NextFrame(ctx)
		if e != nil {
			t.Fatal(e)
		}
		check(f.Buffer, x.col)
		if e = x.c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: x.key, Down: true}); e != nil {
			t.Fatal(e)
		}
		if e = x.c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: x.key}); e != nil {
			t.Fatal(e)
		}
	}
	// Read real X event deliveries (not server success codes) and prove each
	// targeted window saw its two protocol-specific key presses.
	count := map[xproto.Window]int{}
	wait := time.NewTicker(5 * time.Millisecond)
	defer wait.Stop()
	for count[a] < 2 || count[b] < 2 {
		ev, err := c.PollForEvent()
		if err != nil {
			t.Fatal(err)
		}
		if ev == nil {
			select {
			case <-ctx.Done():
				t.Fatal("input delivery missing", count)
			case <-wait.C:
			}
			continue
		}
		if ev, ok := ev.(xproto.KeyPressEvent); ok {
			count[ev.Event]++
		}
	}
	if count[a] != 2 || count[b] != 2 {
		t.Fatal("cross-routed input", count)
	}
	_ = na.Close()
	_ = nb.Close()
	<-dna
	<-dnb
	t.Log("same VNC server distinct passwords selected distinct real XComposite window sources; wrong password never invoked policy; native authenticated bindings selected same windows concurrently, no ungranted features, exact real event delivery and cross-protocol lease rejection")
}
