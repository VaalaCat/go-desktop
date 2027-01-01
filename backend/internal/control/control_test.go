//go:build !android && !ios

package control

import (
	"context"
	"errors"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/aiwaki/makc"
	"image"
	"reflect"
	"testing"
)

type recorder struct{ events []string }

func (r *recorder) add(v string) error { r.events = append(r.events, v); return nil }
func (r *recorder) PressKey(_ context.Context, k makc.Key) error {
	return r.add(fmt.Sprintf("key+%d", k))
}
func (r *recorder) ReleaseKey(_ context.Context, k makc.Key) error {
	return r.add(fmt.Sprintf("key-%d", k))
}
func (r *recorder) Text(_ context.Context, s string) error { return r.add("text:" + s) }
func (r *recorder) Move(_ context.Context, p image.Point) error {
	return r.add(fmt.Sprintf("move:%d,%d", p.X, p.Y))
}
func (r *recorder) PressButton(_ context.Context, b makc.MouseButton) error {
	return r.add(fmt.Sprintf("button+%d", b))
}
func (r *recorder) ReleaseButton(_ context.Context, b makc.MouseButton) error {
	return r.add(fmt.Sprintf("button-%d", b))
}
func (r *recorder) Wheel(_ context.Context, n int) error  { return r.add(fmt.Sprintf("wheel:%d", n)) }
func (r *recorder) HWheel(_ context.Context, n int) error { return r.add(fmt.Sprintf("hwheel:%d", n)) }
func TestRetinaNegativeOrigin(t *testing.T) {
	g := Geometry{X: -800, Y: -200, W: 800, H: 600}
	p, e := mapPoint(image.Pt(1599, 1199), image.Pt(1600, 1200), g)
	if e != nil || p != image.Pt(-1, 399) {
		t.Fatal(p, e)
	}
	p, e = mapPoint(image.Pt(0, 0), image.Pt(1600, 1200), g)
	if e != nil || p != image.Pt(-800, -200) {
		t.Fatal(p, e)
	}
	if _, e := mapPoint(image.Pt(1600, 0), image.Pt(1600, 1200), g); e == nil {
		t.Fatal("accepted out-of-bounds point")
	}
	g.Rotation = 90
	if _, e := mapPoint(image.Pt(0, 0), image.Pt(1600, 1200), g); e == nil {
		t.Fatal("rotation not supported in P1")
	}
}
func TestKeysAndReset(t *testing.T) {
	ctx := context.Background()
	r := &recorder{}
	g := Geometry{W: 800, H: 600}
	c := NewController(r, image.Pt(800, 600), g, func() (Geometry, error) { return g, nil })
	for _, e := range []desktop.Event{{Kind: desktop.Key, Keysym: 'a', Down: true}, {Kind: desktop.Key, Keysym: 'a'}, {Kind: desktop.Key, Keysym: 0x01004e2d, Down: true}, {Kind: desktop.Key, Keysym: 0x01004e2d}, {Kind: desktop.Key, Keysym: '!', Down: true}, {Kind: desktop.Key, Keysym: '!'}, {Kind: desktop.Key, Keysym: 0xffeb, Down: true}, {Kind: desktop.Key, Keysym: 'c', Down: true}, {Kind: desktop.Key, Keysym: 'c'}} {
		if err := c.Input(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if e := c.ResetInput(ctx); e != nil {
		t.Fatal(e)
	}
	want := []string{"key+65", "key-65", "text:中", "text:!", "key+91", "key+67", "key-67", "key-91"}
	if !reflect.DeepEqual(r.events, want) {
		t.Fatalf("%v != %v", r.events, want)
	}
	if err := c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 0xdead, Down: true}); !errors.Is(err, desktop.ErrUnsupportedInput) {
		t.Fatal(err)
	}
}
func TestPointerEdgesAndGeometryChange(t *testing.T) {
	ctx := context.Background()
	r := &recorder{}
	g := Geometry{X: -800, W: 800, H: 600}
	c := NewController(r, image.Pt(1600, 1200), g, func() (Geometry, error) { return g, nil })
	for _, mask := range []uint8{1, 9, 9, 1, 0} {
		if e := c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(0, 0), Buttons: mask}); e != nil {
			t.Fatal(e)
		}
	}
	want := []string{"move:-800,0", "button+1", "move:-800,0", "wheel:1", "move:-800,0", "move:-800,0", "move:-800,0", "button-1"}
	if !reflect.DeepEqual(r.events, want) {
		t.Fatalf("%v != %v", r.events, want)
	}
	if e := c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(50, 50), Buttons: 1}); e != nil {
		t.Fatal(e)
	}
	g.W = 900
	if e := c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(50, 50), Buttons: 1}); e == nil {
		t.Fatal("geometry change accepted")
	}
	if r.events[len(r.events)-1] != "button-1" {
		t.Fatal("button was not released on geometry mismatch", r.events)
	}
}

func (r *recorder) Physical(_ context.Context, u desktop.KeyUsage, down bool) error {
	return r.add(fmt.Sprintf("physical:%d:%t", u, down))
}
func TestNativeTextVsPhysical(t *testing.T) {
	ctx := context.Background()
	r := &recorder{}
	g := Geometry{W: 800, H: 600}
	c := NewController(r, image.Pt(800, 600), g, func() (Geometry, error) { return g, nil })
	if e := c.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e := c.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
		t.Fatal(e)
	}
	if e := c.TypeText(ctx, "你好 desktop-client 🐱"); e != nil {
		t.Fatal(e)
	}
	if e := c.KeyPhysical(ctx, desktop.KeyUsageLeftControl, true); e != nil {
		t.Fatal(e)
	}
	if e := c.TypeText(ctx, "not a shortcut"); e == nil {
		t.Fatal("text while control held")
	}
	if e := c.ResetInput(ctx); e != nil {
		t.Fatal(e)
	}
	want := []string{"physical:4:true", "physical:4:false", "text:你好 desktop-client 🐱", "physical:224:true", "physical:224:false"}
	if !reflect.DeepEqual(r.events, want) {
		t.Fatal(r.events, want)
	}
	if s, ok := pcScan(desktop.KeyUsageA); !ok || s.code != 0x1e || s.extended {
		t.Fatal(s)
	}
	if s, ok := pcScan(desktop.KeyUsageRightControl); !ok || s.code != 0x1d || !s.extended {
		t.Fatal(s)
	}
}

func TestPhysicalKeypadAndOwnership(t *testing.T) {
	for u, want := range map[desktop.KeyUsage]pcScanCode{
		0x49: {0x52, true}, 0x54: {0x35, true}, 0x58: {0x1c, true},
		0x59: {0x4f, false}, 0x62: {0x52, false}, 0x63: {0x53, false}, 0x64: {0x56, false},
	} {
		if got, ok := pcScan(u); !ok || got != want {
			t.Fatal(u, got, want)
		}
	}
	if usageKey(0x59) != makc.KeyNumpad1 || usageKey(0x63) != makc.KeyDecimal || usageKey(0x58) != 0 {
		t.Fatal("Darwin keypad mapping must not alias keypad Enter with Return")
	}
	ctx := context.Background()
	r := &recorder{}
	g := Geometry{W: 800, H: 600}
	c := NewController(r, image.Pt(800, 600), g, func() (Geometry, error) { return g, nil })
	if e := c.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e := c.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	if e := c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	if e := c.TypeText(ctx, "no shortcut"); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	if e := c.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
		t.Fatal(e)
	}
	if e := c.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}); e != nil {
		t.Fatal(e)
	}
	if e := c.KeyPhysical(ctx, desktop.KeyUsageA, true); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	if e := c.ResetInput(ctx); e != nil {
		t.Fatal(e)
	}
	want := []string{"physical:4:true", "physical:4:false", "key+65", "key-65"}
	if !reflect.DeepEqual(r.events, want) {
		t.Fatal(r.events, want)
	}
}

func TestLogicalAliasReleaseAndReset(t *testing.T) {
	ctx := context.Background()
	r := &recorder{}
	g := Geometry{W: 800, H: 600}
	c := NewController(r, image.Pt(800, 600), g, func() (Geometry, error) { return g, nil })
	for _, e := range []desktop.Event{
		{Kind: desktop.Key, Keysym: 0xffe7, Down: true},
		{Kind: desktop.Key, Keysym: 0xffeb, Down: true},
		{Kind: desktop.Key, Keysym: 0xffe7, Down: false},
	} {
		if err := c.Input(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.events) != 2 {
		t.Fatalf("aliased modifier released prematurely: %v", r.events)
	}
	if err := c.ResetInput(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.events) != 3 || r.events[2] != "key-91" {
		t.Fatalf("modifier reset: %v", r.events)
	}
}

type scrollRecorder struct {
	recorder
	precise []desktop.Event
}

func (r *scrollRecorder) ScrollCapabilities() desktop.ScrollUnit { return desktop.ScrollPixels }
func (r *scrollRecorder) PreciseScroll(_ context.Context, e desktop.Event) error {
	r.precise = append(r.precise, e)
	return nil
}

func TestPreciseScrollKeepsAxesAndHeldButtons(t *testing.T) {
	ctx := context.Background()
	r := &scrollRecorder{}
	g := Geometry{X: -800, W: 800, H: 600}
	c := NewController(r, image.Pt(1600, 1200), g, func() (Geometry, error) { return g, nil })
	if err := c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(20, 20), Buttons: 1}); err != nil {
		t.Fatal(err)
	}
	e := desktop.ScrollEvent(image.Pt(100, 200), desktop.ScrollPixels, 3, -9)
	if err := c.Input(ctx, e); err != nil {
		t.Fatal(err)
	}
	if c.buttons != 1 || len(r.precise) != 1 || r.precise[0].Position != image.Pt(-750, 100) || r.precise[0].ScrollX != 3 || r.precise[0].ScrollY != -9 {
		t.Fatal(c.buttons, r.precise)
	}
	e.ScrollUnit = desktop.ScrollWheel120
	if err := c.Input(ctx, e); !errors.Is(err, desktop.ErrUnsupportedInput) {
		t.Fatal("unsupported unit", err)
	}
}
