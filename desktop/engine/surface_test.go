package engine

import (
	"context"
	"image"
	"sync/atomic"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type surfaceProvider struct {
	*provider
	released atomic.Int32
}
type surfaceDesktop struct {
	desktop.Desktop
	store frame.SurfaceStore
}

func (p *surfaceProvider) Open(ctx context.Context, s desktop.Spec) (desktop.Desktop, error) {
	d, err := p.provider.Open(ctx, s)
	if err != nil {
		return nil, err
	}
	n, err := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: image.Pt(4, 4)}, p.opens, nil, func() { p.released.Add(1) })
	if err != nil {
		d.Close()
		return nil, err
	}
	out := &surfaceDesktop{Desktop: d}
	err = out.store.Publish(frame.SurfaceFrame{Surface: n, Sequence: 1})
	n.Close()
	if err != nil {
		out.Close()
		return nil, err
	}
	return out, nil
}
func (d *surfaceDesktop) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	return d.store.SnapshotSurface(ctx)
}
func (d *surfaceDesktop) Close() error { d.store.Close(); return d.Desktop.Close() }
func TestSurfaceLeaseAcrossSwitch(t *testing.T) {
	ctx := context.Background()
	p := &surfaceProvider{provider: &provider{}}
	s, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	v := s.Attach(false)
	f, ch, err := v.(frame.SurfaceSource).SnapshotSurface(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e := s.Switch(ctx, desktop.Spec{}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("old surface source didn't notify on switch")
	}
	if p.released.Load() != 0 {
		t.Fatal("outstanding reader released early")
	}
	if e := f.Surface.Use(ctx, func(_ frame.SurfaceDesc, h any) error {
		if h.(int) != 1 {
			t.Fatalf("old handle changed: %v", h)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	next, _, err := s.SnapshotSurface(ctx)
	if err != nil || next.Sequence <= f.Sequence {
		t.Fatal(next, err)
	}
	f.Close()
	if p.released.Load() != 1 {
		t.Fatal("old native object leaked")
	}
	v.Close()
	s.Close()
	if p.released.Load() != 1 {
		t.Fatal("new lease released early")
	}
	next.Close()
	if p.released.Load() != 2 {
		t.Fatal("new surface leaked")
	}
}

// A provider that returns an exact pair under one capture acquisition.
type pairProvider struct {
	*provider
	released atomic.Int32
}
type pairDesktop struct {
	desktop.Desktop
	released *atomic.Int32
}

func (p *pairProvider) Open(ctx context.Context, s desktop.Spec) (desktop.Desktop, error) {
	d, err := p.provider.Open(ctx, s)
	if err != nil {
		return nil, err
	}
	return &pairDesktop{d, &p.released}, nil
}
func (p *pairDesktop) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	f, ch, err := p.Desktop.Snapshot(ctx)
	if err != nil {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, err
	}
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: f.Buffer.Bounds().Size()}, f.Sequence, nil, func() { p.released.Add(1) })
	return frame.AsPixelFrame(f), frame.SurfaceFrame{Surface: s, Sequence: f.Sequence, Time: f.Time}, ch, e
}
func TestCoherentPairEngineSequenceAndLease(t *testing.T) {
	ctx := context.Background()
	p := &pairProvider{provider: &provider{}}
	s, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v := s.Attach(false)
	defer v.Close()
	a, lease, ch, err := desktop.ReadVisual(ctx, v)
	if err != nil || lease.Surface == nil || lease.Sequence != a.Sequence || !lease.Time.Equal(a.Time) {
		t.Fatal(a.Sequence, lease.Sequence, err)
	}
	if err = s.Switch(ctx, desktop.Spec{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("old pair did not notify")
	}
	b, l2, _, err := desktop.ReadVisual(ctx, v)
	if err != nil || l2.Surface == nil || l2.Sequence != b.Sequence || b.Sequence <= a.Sequence {
		t.Fatal(b.Sequence, l2.Sequence, err)
	}
	if p.released.Load() != 0 {
		t.Fatal("old lease prematurely freed")
	}
	lease.Close()
	l2.Close()
	if p.released.Load() != 2 {
		t.Fatal("lease leak")
	}
}

// A display view used by ordinary hybrid remote-desktop callers retains
// the native lease only at a same-acquisition identity transform. A manual
// or adaptive geometry/color change remains a normal exact CPU snapshot.
func TestScaledViewportCoherentPairAndFallback(t *testing.T) {
	ctx := t.Context()
	p := &pairProvider{provider: &provider{}}
	s, err := Open(ctx, p, desktop.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v := s.AttachScaledViewport(true)
	defer v.Close()
	first, _, err := desktop.ReadSnapshot(ctx, v, frame.SnapshotPaired)
	if err != nil || first.Surface == nil || first.Size != image.Pt(4, 4) || first.InputGeneration == 0 {
		t.Fatal(first, err)
	}
	if desc, e := first.Surface.Desc(); e != nil || desc.Size != first.Size {
		t.Fatal(desc, e)
	}
	defer first.Close()
	if err = v.(desktop.AdaptiveOutputSizer).SetAdaptiveOutputScale(ctx, 50); err != nil {
		t.Fatal(err)
	}
	small, _, err := desktop.ReadSnapshot(ctx, v, frame.SnapshotPaired)
	if err != nil || small.Surface != nil || small.Size != image.Pt(2, 2) || small.Generation <= first.Generation || small.InputGeneration != first.InputGeneration {
		t.Fatal(small, err)
	}
	if err = v.(desktop.AdaptiveOutputSizer).SetAdaptiveOutputScale(ctx, 100); err != nil {
		t.Fatal(err)
	}
	full, _, err := desktop.ReadSnapshot(ctx, v, frame.SnapshotPaired)
	if err != nil || full.Surface == nil || full.Sequence <= small.Sequence || full.Generation <= small.Generation || full.InputGeneration != first.InputGeneration {
		t.Fatal(full, err)
	}
	full.Close()
	if p.released.Load() != 1 {
		t.Fatal("incorrect native lease ownership", p.released.Load())
	}
	if err = v.(desktop.ColorDepthSetter).SetColorDepth(ctx, frame.ColorDepthRGB565); err != nil {
		t.Fatal(err)
	}
	reduced, _, err := desktop.ReadSnapshot(ctx, v, frame.SnapshotPaired)
	if err != nil || reduced.Surface != nil {
		t.Fatal("wrong surface for reduced color", err)
	}
}
