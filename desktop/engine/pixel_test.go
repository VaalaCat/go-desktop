package engine

import (
	"context"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// A non-contiguous renderer fixture ensures fast-path snapshots never cause
// materialization, even when an Agent uses the legacy Snapshot beside RFB.
type countedPixels struct {
	b                *frame.Buffer
	materializations int
}

func (p *countedPixels) Bounds() image.Rectangle    { return p.b.Bounds() }
func (p *countedPixels) Row(y, x, w int) []byte     { return p.b.Row(y, x, w) }
func (p *countedPixels) Validate(n int) error       { return p.b.Validate(n) }
func (p *countedPixels) Materialize() *frame.Buffer { p.materializations++; return p.b }

type pixelDesktop struct {
	desktop.Desktop
	pix     *countedPixels
	seq     uint64
	damage  []image.Rectangle
	trail   []frame.DamageSpan
	changed chan struct{}
}

func (p *pixelDesktop) PixelSnapshot(context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	return frame.PixelFrame{Buffer: p.pix, Sequence: p.seq, DamageBase: p.seq - 1, Damage: p.damage, DamageTrail: p.trail}, p.changed, nil
}
func (p *pixelDesktop) advance() {
	next := p.pix.b.Clone()
	next.Pix[0]++
	p.pix = &countedPixels{b: next}
	p.seq++
	p.damage = []image.Rectangle{image.Rect(0, 0, 1, 1)}
	p.trail = frame.ExtendDamageTrail(p.trail, p.seq-1, p.seq, p.damage)
	close(p.changed)
	p.changed = make(chan struct{})
}
func (p *pixelDesktop) Close() error { close(p.changed); return p.Desktop.Close() }

type pixelProvider struct {
	*provider
	current *pixelDesktop
}

func (p *pixelProvider) Open(ctx context.Context, s desktop.Spec) (desktop.Desktop, error) {
	d, err := p.provider.Open(ctx, s)
	if err != nil {
		return nil, err
	}
	b, _ := frame.New(4, 4, 0)
	p.current = &pixelDesktop{Desktop: d, pix: &countedPixels{b: b}, seq: 1, changed: make(chan struct{})}
	return p.current, nil
}
func TestSharedPixelAndMaterializedSequence(t *testing.T) {
	ctx := context.Background()
	p := &pixelProvider{provider: &provider{}}
	s, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v := s.Attach(false)
	defer v.Close()
	a, ch, err := desktop.ReadPixels(ctx, v)
	if err != nil || p.current.pix.materializations != 0 || a.Sequence != 1 {
		t.Fatal(a, err)
	}
	b, _, err := s.Snapshot(ctx)
	if err != nil || b.Sequence != a.Sequence || b.Buffer != p.current.pix.b || p.current.pix.materializations != 1 {
		t.Fatal(b, err)
	}
	p.current.advance()
	select {
	case <-ch:
	default:
		t.Fatal("pixel notification missing")
	}
	c, _, err := s.Snapshot(ctx)
	if err != nil || c.Sequence != 2 || c.DamageBase != 1 || c.Buffer.Pix[0] != 1 || b.Buffer.Pix[0] != 0 {
		t.Fatal(c, err)
	}
	d, _, err := desktop.ReadPixels(ctx, v)
	if err != nil || d.Sequence != c.Sequence || d.DamageBase != c.DamageBase || p.current.pix.materializations != 1 {
		t.Fatal(d, err)
	}
	if err = s.Switch(ctx, desktop.Spec{}); err != nil {
		t.Fatal(err)
	}
	f, _, err := desktop.ReadPixels(ctx, v)
	if err != nil || f.Sequence != 3 || f.Damage != nil || f.DamageBase != 0 || p.current.pix.materializations != 0 {
		t.Fatal(f, err)
	}
}

func TestPixelTrailRemapsSkippedRawSequences(t *testing.T) {
	ctx := context.Background()
	p := &pixelProvider{provider: &provider{}}
	s, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	first, _, e := s.PixelSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 3; i++ {
		p.current.advance()
	}
	next, _, e := s.PixelSnapshot(ctx)
	if e != nil || next.Sequence != first.Sequence+1 || next.DamageBase != first.Sequence || len(next.Damage) != 3 {
		t.Fatalf("bad remap: %+v %v", next, e)
	}
	for i := 0; i < 2; i++ {
		p.current.advance()
	}
	last, _, e := s.PixelSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	h, ok := last.DamageSince(first.Sequence)
	if !ok || len(h) != 5 {
		t.Fatalf("bad engine history %v %t", h, ok)
	}
	for i := 0; i < 24; i++ {
		p.current.advance()
	}
	expired, _, e := s.PixelSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := expired.DamageSince(last.Sequence); ok {
		t.Fatal("engine retained expired/raw gap")
	}
	if err := s.Switch(ctx, desktop.Spec{}); err != nil {
		t.Fatal(err)
	}
	switched, _, e := s.PixelSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if len(switched.DamageTrail) != 0 || switched.Damage != nil {
		t.Fatal("source-switch trail leak")
	}
}
