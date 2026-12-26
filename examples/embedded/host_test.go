package embedded

import (
	"context"
	"errors"
	"image"
	"image/color"
	"testing"
	"time"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type fixtureProvider struct {
	// The same prebuilt immutable frames are used by every benchmark case.
	frames  []*frame.Buffer
	opened  int
	current *fixtureDesktop
}

func (p *fixtureProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, TextInput: true, Clipboard: true}, nil
}
func (p *fixtureProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "fixture", PixelSize: p.frames[0].Bounds().Size()}}, nil
}
func (p *fixtureProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	d, e := memory.NewOwned(p.frames[p.opened%len(p.frames)])
	if e != nil {
		return nil, e
	}
	p.opened++
	p.current = &fixtureDesktop{Desktop: d}
	return p.current, nil
}

type fixtureDesktop struct {
	*memory.Desktop
	text string
	clip desktop.ClipboardContent
}

func (d *fixtureDesktop) TypeText(_ context.Context, text string) error { d.text = text; return nil }
func (d *fixtureDesktop) SetClipboard(_ context.Context, c desktop.ClipboardContent) error {
	if err := c.Validate(); err != nil {
		return err
	}
	d.clip = c.Clone()
	return nil
}
func (d *fixtureDesktop) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return desktop.ClipboardSnapshot{Sequence: 1, Content: d.clip.Clone()}, nil, nil
}

func fixture(t testing.TB, w, h int) *fixtureProvider {
	t.Helper()
	p := &fixtureProvider{}
	for i := 0; i < 2; i++ {
		b, e := frame.New(w, h, 0)
		if e != nil {
			t.Fatal(e)
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				n := y*b.Stride + x*4
				b.Pix[n], b.Pix[n+1], b.Pix[n+2], b.Pix[n+3] = byte((x+i*41)%256), byte(y%256), byte((x+y+i*29)%256), 255
			}
		}
		p.frames = append(p.frames, b)
	}
	return p
}

func TestPersistentHostFixture(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p := fixture(t, 16, 8)
	h, e := Open(ctx, godesktop.WithProvider(p), godesktop.WithInput(), godesktop.WithClipboard())
	if e != nil {
		t.Fatal(e)
	}
	defer h.Close()
	caps, e := h.Capabilities(ctx)
	if e != nil || !caps.Input || !caps.TextInput || !caps.Clipboard || !caps.Capture {
		t.Fatal(caps, e)
	}
	screen, e := h.Screenshot(ctx)
	if e != nil || screen.Bounds().Size() != image.Pt(16, 8) {
		t.Fatal(screen, e)
	}
	if got := screen.NRGBAAt(3, 4); got != (color.NRGBA{R: 7, G: 4, B: 3, A: 255}) {
		t.Fatal(got)
	}
	f, e := h.NextPixels(ctx, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	peer, e := h.ReadView()
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	peerFrame, _, e := desktop.ReadSnapshot(ctx, peer, frame.SnapshotCPU)
	if e != nil {
		t.Fatal(e)
	}
	defer peerFrame.Close()
	if f.Pixels != peerFrame.Pixels || f.Sequence != peerFrame.Sequence || p.opened != 1 {
		t.Fatal("reader did not share capture")
	}
	// Wait before a publish, to exercise notification-driven subscription.
	type result struct {
		s   frame.Snapshot
		err error
	}
	ready := make(chan result, 1)
	go func() { s, e := h.NextPixels(ctx, f.Sequence); ready <- result{s, e} }()
	if e = p.current.PublishOwned(p.frames[1]); e != nil {
		t.Fatal(e)
	}
	next := <-ready
	if next.err != nil {
		t.Fatal(next.err)
	}
	defer next.s.Close()
	if next.s.Sequence <= f.Sequence || next.s.Pixels.Row(4, 3, 1)[0] != 44 {
		t.Fatal(next.s)
	}
	if f.Pixels.Row(4, 3, 1)[0] != 3 || screen.NRGBAAt(3, 4).B != 3 {
		t.Fatal("old pixels mutated")
	}
	timeout, stop := context.WithTimeout(ctx, 15*time.Millisecond)
	defer stop()
	if stale, e := h.NextPixels(timeout, next.s.Sequence); !errors.Is(e, context.DeadlineExceeded) {
		stale.Close()
		t.Fatal("idle wait did not cancel", e)
	}
	if e = h.Click(ctx, image.Pt(3, 4), godesktop.Left); e != nil {
		t.Fatal(e)
	}
	down, up := <-p.current.Events(), <-p.current.Events()
	if down.Buttons != 1 || up.Buttons != 0 || down.Position != image.Pt(3, 4) {
		t.Fatal(down, up)
	}
	if e = h.TypeText(ctx, "你好🐋"); e != nil || p.current.text != "你好🐋" {
		t.Fatal(e, p.current.text)
	}
	if e = h.SetClipboard(ctx, desktop.ClipboardContent{Text: "fixture"}); e != nil {
		t.Fatal(e)
	}
	c, e := h.Clipboard(ctx)
	if e != nil || c.Text != "fixture" {
		t.Fatal(c, e)
	}
	if e = peer.Close(); e != nil {
		t.Fatal(e)
	}
	if _, e = h.Screenshot(ctx); e != nil || p.opened != 1 {
		t.Fatal(e, p.opened)
	}
}

func TestPersistentHostNoImplicitPermission(t *testing.T) {
	ctx := context.Background()
	p := fixture(t, 16, 8)
	h, e := Open(ctx, godesktop.WithProvider(p))
	if e != nil {
		t.Fatal(e)
	}
	defer h.Close()
	if e = h.TypeText(ctx, "no"); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	if e = h.Click(ctx, image.Pt(3, 4), godesktop.Left); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	if _, e = h.Clipboard(ctx); !errors.Is(e, desktop.ErrUnsupportedClipboard) {
		t.Fatal(e)
	}
	if e = h.SetClipboard(ctx, desktop.ClipboardContent{Text: "no"}); !errors.Is(e, desktop.ErrUnsupportedClipboard) {
		t.Fatal(e)
	}
	if p.current.text != "" || p.current.clip.Text != "" {
		t.Fatal("unapproved mutation")
	}
}
