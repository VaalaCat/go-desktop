package godesktop

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

type fakeProvider struct{ d *fakeDesktop }

func (p fakeProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, PhysicalKeys: true, TextInput: true, Clipboard: true}, nil
}
func (p fakeProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "fixture", PixelSize: image.Pt(8, 8)}}, nil
}
func (p fakeProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) { return p.d, nil }

type keyEvent struct {
	k    Key
	down bool
}
type fakeDesktop struct {
	*memory.Desktop
	keys      []keyEvent
	text      string
	clipboard desktop.ClipboardContent
	fail      bool
	resets    int
}

func (d *fakeDesktop) KeyPhysical(_ context.Context, k Key, down bool) error {
	d.keys = append(d.keys, keyEvent{k, down})
	if d.fail && down && k == 0x04 {
		return errors.New("fixture injection failure")
	}
	return nil
}
func (d *fakeDesktop) TypeText(_ context.Context, s string) error { d.text = s; return nil }
func (d *fakeDesktop) SetClipboard(_ context.Context, c desktop.ClipboardContent) error {
	d.clipboard = c.Clone()
	return nil
}
func (d *fakeDesktop) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return desktop.ClipboardSnapshot{Sequence: 1, Content: d.clipboard.Clone()}, nil, nil
}
func (d *fakeDesktop) ResetInput(context.Context) error { d.resets++; return nil }

func fake(t *testing.T) *fakeDesktop {
	b, _ := frame.New(8, 8, 0)
	copy(b.Pix, []byte{10, 20, 30, 255})
	d, e := memory.New(b)
	if e != nil {
		t.Fatal(e)
	}
	return &fakeDesktop{Desktop: d}
}
func TestEasySDKCaptureAndPermission(t *testing.T) {
	ctx := context.Background()
	d := fake(t)
	s, e := Open(ctx, WithProvider(fakeProvider{d}))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	c, e := s.Capabilities(ctx)
	if e != nil || c.Input || c.Clipboard || !c.Capture {
		t.Fatal(c, e)
	}
	p, e := s.Pixel(ctx, 0, 0)
	if e != nil || p != (color.NRGBA{R: 30, G: 20, B: 10, A: 255}) {
		t.Fatal(p, e)
	}
	screen, e := s.CaptureRegion(ctx, image.Rect(0, 0, 2, 3))
	if e != nil || screen.Bounds().Size() != image.Pt(2, 3) {
		t.Fatal(e)
	}
	var buf bytes.Buffer
	if e = s.WritePNG(ctx, &buf); e != nil {
		t.Fatal(e)
	}
	img, e := png.Decode(&buf)
	if e != nil || img.Bounds().Size() != image.Pt(8, 8) {
		t.Fatal(e)
	}
	if e = s.Click(ctx, 1, 1); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	if _, e = s.Clipboard(ctx); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	if _, e = s.Attach(true); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	f, e := s.Capture(ctx)
	if e != nil {
		t.Fatal(e)
	}
	ctx2, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, e = s.WaitFrame(ctx2, f.Sequence); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
}
func TestEasySDKInputAndHandoff(t *testing.T) {
	ctx := context.Background()
	d := fake(t)
	s, e := Open(ctx, WithProvider(fakeProvider{d}), WithInput(), WithClipboard())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Click(ctx, 3, 4); e != nil {
		t.Fatal(e)
	}
	down, up := <-d.Events(), <-d.Events()
	if down.Buttons != 1 || up.Buttons != 0 || down.Position != image.Pt(3, 4) {
		t.Fatal(down, up)
	}
	if e = s.Scroll(ctx, 4, 4, 1, -1); e != nil {
		t.Fatal(e)
	}
	want := []uint8{8, 0, 32, 0}
	for _, b := range want {
		if got := (<-d.Events()).Buttons; got != b {
			t.Fatal(got, b)
		}
	}
	if e = s.Tap(ctx, "ctrl", "a"); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(d.keys, []keyEvent{{Ctrl, true}, {4, true}, {4, false}, {Ctrl, false}}) {
		t.Fatal(d.keys)
	}
	if e = s.TypeText(ctx, "你好😀"); e != nil || d.text != "你好😀" {
		t.Fatal(e, d.text)
	}
	if e = s.SetClipboard(ctx, desktop.ClipboardContent{Text: "fixture"}); e != nil {
		t.Fatal(e)
	}
	got, e := s.Clipboard(ctx)
	if e != nil || got.Text != "fixture" {
		t.Fatal(got, e)
	}
	peer, e := s.Attach(true)
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	ev := desktop.Event{Kind: desktop.Pointer, Position: image.Pt(3, 3)}
	if e = peer.(desktop.InputSink).Input(ctx, ev); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	if e = s.ReleaseControl(ctx); e != nil {
		t.Fatal(e)
	}
	if e = peer.(desktop.InputSink).Input(ctx, ev); e != nil {
		t.Fatal(e)
	}
	if e = peer.Close(); e != nil {
		t.Fatal(e)
	}
	d.fail = true
	before := d.resets
	if e = s.Tap(ctx, "ctrl", "a"); e == nil || d.resets <= before {
		t.Fatal("failed chord did not reset", e, d.resets)
	}
}

func TestUnifiedSnapshotAndWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d := fake(t)
	s, e := Open(ctx, WithProvider(fakeProvider{d}))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	f, e := s.Snapshot(ctx)
	if e != nil || f.Pixels == nil || f.Surface != nil || f.Size != image.Pt(8, 8) {
		t.Fatal(f, e)
	}
	defer f.Close()
	if _, e = s.Snapshot(ctx, SnapshotNative); !errors.Is(e, frame.ErrSurfaceUnavailable) {
		t.Fatal(e)
	}
	// Capture is still the original simple immutable standard image path.
	old, e := s.Capture(ctx)
	if e != nil {
		t.Fatal(e)
	}
	next := old.Buffer.Clone()
	next.Pix[0] ^= 127
	if e = d.Publish(next); e != nil {
		t.Fatal(e)
	}
	b, e := s.WaitSnapshot(ctx, f.Sequence, SnapshotCPU)
	if e != nil || b.Sequence <= f.Sequence || b.Pixels.Row(0, 0, 1)[0] != next.Pix[0] {
		t.Fatal(b, e)
	}
	b.Close()
}

func TestManagedVirtualDisplayRequiresCompatibleProvider(t *testing.T) {
	t.Setenv("XDG_SESSION_TYPE", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if _, _, err := resolve(context.Background(), []Option{WithManagedVirtualDisplay()}); err == nil {
		t.Fatal("managed virtual display silently selected a platform default")
	}
	p := fakeProvider{fake(t)}
	defer p.d.Close()
	o, _, err := resolve(context.Background(), []Option{WithProvider(p), WithManagedVirtualDisplay()})
	if err != nil || !o.spec.Virtual || o.spec.Size != (image.Point{}) || o.spec.DisplayID != "" {
		t.Fatalf("bad virtual spec %+v %v", o.spec, err)
	}
	for _, opts := range [][]Option{{WithProvider(p), WithDisplay("fixture"), WithManagedVirtualDisplay()}, {WithProvider(p), WithManagedVirtualDisplay(), WithDisplay("fixture")}} {
		if _, _, err = resolve(context.Background(), opts); err == nil {
			t.Fatal("virtual and real display conflict accepted")
		}
	}
}

type modeFixture struct {
	specs    []desktop.Spec
	selected string
	fail     bool
}

func (p *modeFixture) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, VirtualDisplay: true}, nil
}
func (p *modeFixture) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "fixture", PixelSize: image.Pt(8, 8)}}, nil
}
func (p *modeFixture) Open(_ context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	p.specs = append(p.specs, spec)
	if p.fail {
		return nil, errors.New("open failed")
	}
	sz := spec.Size
	if sz == (image.Point{}) {
		sz = image.Pt(8, 8)
	}
	b, e := frame.New(sz.X, sz.Y, 0)
	if e != nil {
		return nil, e
	}
	return memory.New(b)
}
func (p *modeFixture) DisplayModes(context.Context, string) ([]desktop.DisplayMode, error) {
	return []desktop.DisplayMode{{ID: "native-1", PixelSize: image.Pt(800, 600)}}, nil
}
func (p *modeFixture) SetDisplayMode(_ context.Context, _ string, id string) error {
	p.selected = id
	return nil
}
func TestEasySDKDisplayModesAndReplacement(t *testing.T) {
	ctx := context.Background()
	p := &modeFixture{}
	s, e := Open(ctx, WithProvider(p), WithVirtualDisplay(8, 8), WithResize())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	m, e := s.DisplayModes(ctx, "fixture")
	if e != nil || len(m) != 1 {
		t.Fatal(m, e)
	}
	if e = s.SetDisplayMode(ctx, "fixture", m[0].ID); e != nil || p.selected != "native-1" {
		t.Fatal(p.selected, e)
	}
	if e = s.ReplaceVirtualDisplay(ctx, 12, 10); e != nil {
		t.Fatal(e)
	}
	screen, e := s.Screenshot(ctx)
	if e != nil || screen.Bounds().Size() != image.Pt(12, 10) {
		t.Fatal(screen, e)
	}
	p.fail = true
	if e = s.ReplaceVirtualDisplay(ctx, 16, 16); e == nil {
		t.Fatal("failed replacement accepted")
	}
	screen, e = s.Screenshot(ctx)
	if e != nil || screen.Bounds().Size() != image.Pt(12, 10) {
		t.Fatal("old surface lost", e)
	}
}
func TestEasySDKDisplayMutationRequiresPermission(t *testing.T) {
	ctx := context.Background()
	p := &modeFixture{}
	s, e := Open(ctx, WithProvider(p), WithVirtualDisplay(8, 8))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.SetDisplayMode(ctx, "fixture", "native-1"); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	if e = s.ReplaceVirtualDisplay(ctx, 16, 16); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
}

type virtualModeFixture struct {
	modeFixture
	enabled bool
	changes int
}

func (p *virtualModeFixture) VirtualOutputs(context.Context) ([]desktop.VirtualOutput, error) {
	d := desktop.VirtualOutput{ID: "v1", Name: "fixture virtual", Enabled: p.enabled}
	if p.enabled {
		d.CaptureDisplayID = "fixture"
	}
	return []desktop.VirtualOutput{d}, nil
}
func (p *virtualModeFixture) SetVirtualOutputEnabled(_ context.Context, id string, v bool) error {
	if id != "v1" {
		return desktop.ErrDisplayModeUnavailable
	}
	p.enabled = v
	p.changes++
	return nil
}
func TestEasySDKVirtualTargetManagement(t *testing.T) {
	ctx := context.Background()
	p := &virtualModeFixture{}
	s, e := Open(ctx, WithProvider(p))
	if e != nil {
		t.Fatal(e)
	}
	if v, e := s.VirtualOutputs(ctx); e != nil || len(v) != 1 || v[0].Enabled {
		t.Fatal(v, e)
	}
	if e = s.SetVirtualOutputEnabled(ctx, "v1", true); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(ctx, WithProvider(p), WithVirtualOutputManagement(), WithDisplay("fixture"))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.SetVirtualOutputEnabled(ctx, "v1", true); e != nil || !p.enabled {
		t.Fatal(e)
	}
	if e = s.SetVirtualOutputEnabled(ctx, "v1", false); e == nil {
		t.Fatal("disabled current capture")
	}
	if e = s.Switch(ctx, desktop.Spec{DisplayID: "other"}); e != nil {
		t.Fatal(e)
	}
	if e = s.SetVirtualOutputEnabled(ctx, "v1", false); e != nil || p.enabled || p.changes != 2 {
		t.Fatal(p.enabled, p.changes, e)
	}
}

// A provider that cannot identify its default active output must not permit a
// potentially destructive disable by assuming that the selected output is elsewhere.
func TestVirtualTargetDefaultCaptureMustBeResolved(t *testing.T) {
	ctx := context.Background()
	p := &virtualModeFixture{enabled: true}
	s, e := Open(ctx, WithProvider(p), WithVirtualOutputManagement())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.SetVirtualOutputEnabled(ctx, "v1", false); e == nil {
		t.Fatal("disabled an output while current capture ID was unresolved")
	}
	if !p.enabled || p.changes != 0 {
		t.Fatal("unexpected topology change")
	}
	if e = s.Switch(ctx, desktop.Spec{DisplayID: "other"}); e != nil {
		t.Fatal(e)
	}
	if e = s.SetVirtualOutputEnabled(ctx, "v1", false); e != nil || p.enabled {
		t.Fatal(p.enabled, e)
	}
}

func TestOptionalCapabilitiesAndScaledViewport(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input bool
	}{
		{"view-only", false}, {"input available", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			opts := []Option{WithProvider(fakeProvider{fake(t)}), WithOptionalCapabilities(), WithSeparateCursor(), WithResize(), WithClipboard()}
			if tc.input {
				opts = append(opts, WithInput())
			}
			s, err := Open(ctx, opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			caps, err := s.Capabilities(ctx)
			if err != nil || caps.Cursor || caps.Resize || !caps.Clipboard || caps.Input != tc.input {
				t.Fatalf("capabilities=%+v err=%v", caps, err)
			}
			view, err := s.AttachScaledViewport(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			defer view.Close()
			out, ok := view.(desktop.OutputSizer)
			if !ok {
				t.Fatal("missing output size control")
			}
			if err := out.SetOutputSize(ctx, 50, image.Point{}); err != nil {
				t.Fatal(err)
			}
			f, _, err := view.Snapshot(ctx)
			if err != nil || f.Buffer.Bounds().Size() != image.Pt(4, 4) {
				t.Fatal(f, err)
			}
			if sz, err := s.Size(ctx); err != nil || sz != image.Pt(8, 8) {
				t.Fatal(sz, err)
			}
		})
	}
}

// The provider offers clipboard support, but the opened desktop can deny it.
type deniedClipboardDesktop struct{ *fakeDesktop }

func (d deniedClipboardDesktop) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
}

type deniedClipboardProvider struct{ fakeProvider }

func (p deniedClipboardProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return deniedClipboardDesktop{p.d}, nil
}

func TestOptionalClipboardRequiresOpenSourcePermission(t *testing.T) {
	d := fake(t)
	s, err := Open(t.Context(), WithProvider(deniedClipboardProvider{fakeProvider{d}}), WithOptionalCapabilities(), WithClipboard(), WithInput())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	caps, err := s.Capabilities(t.Context())
	if err != nil || caps.Clipboard || !caps.Input {
		t.Fatalf("capabilities=%+v err=%v", caps, err)
	}
	if err := s.SetClipboard(t.Context(), desktop.ClipboardContent{Text: "must not be copied"}); !errors.Is(err, ErrPermission) {
		t.Fatal(err)
	}
}

func TestSDKDisplayControlSwitchKeepsViewport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	p := &modeFixture{}
	s, err := Open(ctx, WithProvider(p), WithDisplay("other"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	view, err := s.AttachScaledViewport(false)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- session.NewServer(view, session.ServerConfig{TrustedStream: true, Displays: s, AllowDisplayManagement: true}).ServeConn(ctx, a)
	}()
	defer func() { cancel(); a.Close(); <-done }()
	c, err := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames | session.FeatureDisplays | session.FeatureDisplayManagement})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	list, err := c.ListDisplays(ctx)
	if err != nil || len(list) != 1 || list[0].ID != "fixture" {
		t.Fatal(list, err)
	}
	first, err := c.NextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SwitchDisplay(ctx, "fixture"); err != nil {
		t.Fatal(err)
	}
	next, err := c.NextFrame(ctx)
	if err != nil || next.Sequence <= first.Sequence || next.DamageBase != 0 {
		t.Fatal(next.Sequence, next.DamageBase, err)
	}
	if len(p.specs) != 2 || p.specs[1].DisplayID != "fixture" {
		t.Fatal(p.specs)
	}
}
