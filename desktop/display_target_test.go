package desktop

import (
	"context"
	"errors"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

type displayTargetFixture struct {
	ds       []Display
	selected string
}
type displayTargetPixels struct{ size image.Point }

func (d displayTargetPixels) Snapshot(context.Context) (frame.Frame, <-chan struct{}, error) {
	b, e := frame.New(d.size.X, d.size.Y, 0)
	return frame.Frame{Buffer: b, Sequence: 1}, nil, e
}
func (d displayTargetPixels) Close() error { return nil }
func (p *displayTargetFixture) Capabilities(context.Context) (Capabilities, error) {
	return Capabilities{Capture: true}, nil
}
func (p *displayTargetFixture) ListDisplays(context.Context) ([]Display, error) { return p.ds, nil }
func (p *displayTargetFixture) Open(_ context.Context, s Spec) (Desktop, error) {
	p.selected = s.DisplayID
	for _, d := range p.ds {
		if d.ID == s.DisplayID {
			return displayTargetPixels{size: d.PixelSize}, nil
		}
	}
	return nil, ErrTargetUnavailable
}
func TestDisplayAdapterExactSelection(t *testing.T) {
	ctx := context.Background()
	p := &displayTargetFixture{ds: []Display{{ID: "first", Name: "first", Bounds: image.Rect(0, 0, 8, 8), PixelSize: image.Pt(8, 8)}, {ID: "second", Name: "second", Bounds: image.Rect(8, 0, 24, 8), PixelSize: image.Pt(16, 8)}}}
	a := WithDisplayTargets(p)
	list, e := a.ListTargets(ctx)
	if e != nil || len(list) != 2 {
		t.Fatal(list, e)
	}
	ref := list[1].Ref
	if ref.Kind != TargetDisplay || !ref.Valid() {
		t.Fatal(ref)
	}
	source, e := OpenSelection(ctx, a, Spec{Target: ref})
	if e != nil {
		t.Fatal(e)
	}
	defer source.Close()
	if p.selected != "second" {
		t.Fatal("display default substituted", p.selected)
	}
	f, _, e := source.Snapshot(ctx)
	if e != nil || f.Buffer.Bounds().Size() != image.Pt(16, 8) {
		t.Fatal(f, e)
	}
	p.ds = p.ds[:1]
	if _, e = OpenSelection(ctx, a, Spec{Target: ref}); !errors.Is(e, ErrTargetUnavailable) {
		t.Fatal(e)
	}
	if _, e = source.(TargetSource).CurrentTarget(ctx); !errors.Is(e, ErrTargetUnavailable) {
		t.Fatal(e)
	}
}
