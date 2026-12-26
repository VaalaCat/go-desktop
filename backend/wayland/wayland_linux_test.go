//go:build linux && !android

package wayland

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/internal/inputcodes"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
	"golang.org/x/sys/unix"
)

func TestWireArguments(t *testing.T) {
	for _, v := range []string{"", "x", "wl_output", "HEADLESS-1", "施工"} {
		m := append(words(12), stringArg(v)...)
		m = append(m, words(34)...)
		s, next, e := m.str(1)
		if e != nil || s != v {
			t.Fatalf("%q: %q %v", v, s, e)
		}
		n, e := m.u(next)
		if e != nil || n != 34 {
			t.Fatal(n, e)
		}
	}
	for _, m := range []message{nil, words(2), {4, 0, 0, 0, 'a', 'b', 'c', 'd'}} {
		if _, _, e := m.str(0); e == nil {
			t.Fatalf("accepted truncated string %x", m)
		}
	}
}

func TestVirtualKeyboardMapping(t *testing.T) {
	k, e := newKeyboard()
	if e != nil {
		t.Skipf("optional native libxkbcommon/XKB fixture unavailable: %v", e)
	}
	defer k.close()
	for sym, expected := range map[uint32]keyMapping{'a': {30, false}, 'A': {30, true}, '1': {2, false}, '!': {2, true}, 0xffe1: {42, false}, 0xff0d: {28, false}} {
		if got := k.symbols[sym]; got != expected {
			t.Fatalf("keysym %#x got %+v want %+v", sym, got, expected)
		}
	}
	if code, ok := inputcodes.HIDToEvdev(desktop.KeyUsageLeftControl); !ok || code != 29 {
		t.Fatal(code, ok)
	}
	k.updateKey(k.state, 42+8, 1)
	depressed, _ := k.modifiers().u(0)
	if depressed == 0 {
		t.Fatal("shift modifier not conveyed")
	}
	k.updateKey(k.state, 42+8, 0)
	depressed, _ = k.modifiers().u(0)
	if depressed != 0 {
		t.Fatal("modifier not released")
	}
}

func TestPublishDamage(t *testing.T) {
	ctx := context.Background()
	d := &captured{store: framestore.NewStore(100)}
	d.buffer = shmBuffer{width: 3, height: 2, stride: 16, pix: make([]byte, 32)}
	pix := d.buffer.pix
	pix[2] = 255 // red, top left
	if e := d.publish(true, 0, image.Rectangle{}); e != nil {
		t.Fatal(e)
	}
	a, _, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	pix[16+4+1] = 200 // green, x=1 y=1
	r := image.Rect(1, 1, 2, 2)
	if e = d.publish(false, 0, r); e != nil {
		t.Fatal(e)
	}
	b, ch, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if b.Sequence != a.Sequence+1 || b.DamageBase != a.Sequence || len(b.Damage) != 1 || b.Damage[0] != r {
		t.Fatalf("bad hint %+v", b)
	}
	if a.Buffer.Row(1, 1, 1)[1] != 0 || b.Buffer.Row(1, 1, 1)[1] != 200 || b.Buffer.Row(0, 0, 1)[2] != 255 {
		t.Fatal("patch corrupted immutable baseline")
	}
	if e = d.publish(false, 0, r); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
		t.Fatal("unchanged damage woke viewer")
	default:
	}
	if e = d.publish(false, 1, r); e != nil {
		t.Fatal(e)
	}
	c, _, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if c.Buffer.Row(1, 0, 1)[2] != 255 || c.Buffer.Row(0, 1, 1)[1] != 200 {
		t.Fatal("inverted rows wrong")
	}
}
func toPNG(f frame.Frame, path string) error {
	img := image.NewRGBA(f.Buffer.Bounds())
	for y := 0; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			p := f.Buffer.Row(y, x, 1)
			img.SetRGBA(x, y, color.RGBA{R: p[2], G: p[1], B: p[0], A: 255})
		}
	}
	file, e := os.Create(path)
	if e != nil {
		return e
	}
	defer file.Close()
	return png.Encode(file, img)
}

// Independent real headless wlroots compositor. Build testdata/headless-wlroots.c
// against native wlroots 0.18 in a disposable test environment, then set the
// fixture path. Uses only a private socketpair; no physical/user desktop.
func TestHeadlessWLRoots(t *testing.T) {
	bin := os.Getenv("GO_DESKTOP_WLROOTS_FIXTURE")
	if bin == "" {
		t.Skip("set GO_DESKTOP_WLROOTS_FIXTURE for real native wlroots test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pair, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	srv := os.NewFile(uintptr(pair[0]), "fixture-server")
	client := os.NewFile(uintptr(pair[1]), "fixture-client")
	var log bytes.Buffer
	cmd := exec.CommandContext(ctx, bin)
	cmd.ExtraFiles = []*os.File{srv}
	cmd.Stdout = &log
	cmd.Stderr = &log
	if e = cmd.Start(); e != nil {
		srv.Close()
		client.Close()
		t.Fatal(e)
	}
	srv.Close()
	waited := false
	defer func() {
		if !waited {
			cancel()
			_ = cmd.Wait()
			t.Log(log.String())
		}
	}()
	cc, e := net.FileConn(client)
	client.Close()
	if e != nil {
		t.Fatal(e)
	}
	w := newWire(cc.(*net.UnixConn))
	defer w.close()
	p := NewProvider(Options{AllowInput: true})
	reg, e := discoverWire(ctx, p.opt, w)
	if e != nil {
		t.Fatal(e)
	}
	outputs := reg.list()
	if len(outputs) != 1 || outputs[0].size != image.Pt(320, 240) {
		t.Fatalf("outputs %+v", outputs)
	}
	if !reg.has(captureIface, 2) || !reg.has(pointerIface, 2) || !reg.has(keyboardIface, 1) {
		t.Fatal("native compositor extensions absent")
	}
	d, e := p.open(ctx, reg, desktop.Spec{DisplayID: outputs[0].display().ID})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	first, _, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if first.Buffer.Bounds().Size() != image.Pt(320, 240) {
		t.Fatal(first.Buffer.Bounds())
	}
	before := append([]byte(nil), first.Buffer.Row(40, 48, 1)...)
	if !bytes.Equal(before, []byte{0, 0, 255, 255}) {
		t.Fatalf("expected initial red patch got %v", before)
	}
	// Let the compositor's initial damage settle. Subsequent static capture must
	// keep an outstanding damage request, not publish duplicate frames.
	time.Sleep(200 * time.Millisecond)
	idle, ch, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
		t.Fatal("static screen published unexpected duplicate")
	case <-time.After(250 * time.Millisecond):
	}
	input := d.(desktop.InputSink)
	phy := d.(desktop.PhysicalKeySink)
	if e = input.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120), Buttons: 1}); e != nil {
		t.Fatal(e)
	}
	if e = input.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120), Buttons: 0}); e != nil {
		t.Fatal(e)
	}
	if e = input.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120), Buttons: 8}); e != nil {
		t.Fatal(e)
	}
	if e = input.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(160, 120)}); e != nil {
		t.Fatal(e)
	}
	if e = phy.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e = phy.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
		t.Fatal(e)
	}
	if e = d.(desktop.TextSink).TypeText(ctx, "B!"); e != nil {
		t.Fatal(e)
	}
	if e = d.(desktop.TextSink).TypeText(ctx, "b中😀"); e != nil {
		t.Fatal("Unicode virtual keyboard", e)
	}
	if e = d.(desktop.TextSink).TypeText(ctx, "b\n"); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal("control character must reject before typing prefix", e)
	}
	if e = phy.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e = phy.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal("no compositor damage after input")
	}
	next, _, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if next.Sequence <= idle.Sequence || !bytes.Equal(next.Buffer.Row(40, 48, 1), []byte{0, 255, 0, 255}) {
		t.Fatal("native scene didn't repaint green", next.Sequence, next.Buffer.Row(40, 48, 1))
	}
	if !bytes.Equal(first.Buffer.Row(40, 48, 1), before) {
		t.Fatal("first frame mutated")
	}
	if path := os.Getenv("GO_DESKTOP_WLROOTS_SCREENSHOT"); path != "" {
		if e = toPNG(next, path); e != nil {
			t.Fatal(e)
		}
	}
	// Close must cancel an outstanding compositor damage wait even on idle.
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	if e = cmd.Wait(); e != nil {
		t.Fatalf("native compositor fixture: %v\n%s", e, log.String())
	}
	waited = true
	out := log.String()
	t.Logf("actual wlroots events:\n%s; frames %d -> %d, dirty %v (base %d)", out, idle.Sequence, next.Sequence, next.Damage, next.DamageBase)
	if strings.Count(out, "KEY 48 1") != 1 {
		t.Fatal("unsupported text leaked prefix", out)
	}
	for _, event := range []string{"ABS 0.500 0.500", "BUTTON 272 1", "BUTTON 272 0", "KEY 30 1", "KEY 30 0", "AXIS 0 -15.000", "KEY 42 1\nKEY 48 1\nKEY 48 0\nKEY 42 0", "KEY 42 1\nKEY 2 1\nKEY 2 0\nKEY 42 0", "UNICODE 01004e2d", "UNICODE 0101f600"} {
		if !strings.Contains(out, event) {
			t.Fatalf("missing actual compositor event %q", event)
		}
	}
}
