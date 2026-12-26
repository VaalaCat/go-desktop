package engine

import (
	"context"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type coherentProvider struct {
	*provider
	last     *coherentDesktop
	released atomic.Int32
}
type coherentDesktop struct {
	desktop.Desktop
	gpu      frame.SurfaceStore
	p        frame.PixelFrame
	reads    atomic.Int32
	released *atomic.Int32
}

func (p *coherentProvider) Open(ctx context.Context, s desktop.Spec) (desktop.Desktop, error) {
	d, e := p.provider.Open(ctx, s)
	if e != nil {
		return nil, e
	}
	out := &coherentDesktop{Desktop: d, released: &p.released}
	p.last = out
	out.publish(11, nil)
	return out, nil
}
func (d *coherentDesktop) publish(seq uint64, damage []image.Rectangle) {
	at := time.Now()
	b, _ := frame.New(4, 4, 0)
	b.Pix[0] = byte(seq)
	base := d.p.Sequence
	d.p = frame.PixelFrame{Buffer: b, Sequence: seq, Time: at, DamageBase: base, Damage: damage}
	gpu, _ := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceBGRA, Size: image.Pt(4, 4)}, seq, nil, func() { d.released.Add(1) })
	_ = d.gpu.Publish(frame.SurfaceFrame{Surface: gpu, Sequence: seq, Time: at, DamageBase: base, Damage: damage})
	gpu.Close()
}
func (d *coherentDesktop) SnapshotModesCoherent() bool { return true }
func (d *coherentDesktop) SnapshotFrame(ctx context.Context, mode frame.SnapshotMode) (frame.Snapshot, <-chan struct{}, error) {
	gpu, ch, e := d.gpu.SnapshotSurface(ctx)
	if e != nil {
		return frame.Snapshot{}, ch, e
	}
	var p frame.PixelFrame
	if mode != frame.SnapshotNative {
		p = d.p
		d.reads.Add(1)
	}
	if mode == frame.SnapshotCPU {
		gpu.Close()
		gpu = frame.SurfaceFrame{}
	}
	f, e := frame.NewSnapshot(p, gpu)
	if e != nil {
		gpu.Close()
	}
	return f, ch, e
}
func (d *coherentDesktop) Close() error { d.gpu.Close(); return d.Desktop.Close() }
func TestSnapshotModesShareIdentityAndInvalidateAcrossSwitch(t *testing.T) {
	ctx := context.Background()
	p := &coherentProvider{provider: &provider{}}
	eng, e := Open(ctx, p, desktop.Spec{})
	if e != nil {
		t.Fatal(e)
	}
	defer eng.Close()
	v := eng.Attach(false)
	defer v.Close()
	a, ch, e := desktop.ReadSnapshot(ctx, v, frame.SnapshotNative)
	if e != nil || a.Pixels != nil || a.Surface == nil || p.last.reads.Load() != 0 {
		t.Fatal(a, e)
	}
	defer a.Close()
	b, _, e := desktop.ReadSnapshot(ctx, v, frame.SnapshotCPU)
	if e != nil || b.Sequence != a.Sequence || b.Pixels == nil || b.Surface != nil {
		t.Fatal(b, e)
	}
	r := image.Rect(0, 0, 1, 1)
	p.last.publish(12, []image.Rectangle{r})
	select {
	case <-ch:
	default:
		t.Fatal("missing freshness notification")
	}
	c, _, e := desktop.ReadSnapshot(ctx, v, frame.SnapshotPaired)
	if e != nil || c.Sequence <= b.Sequence || c.Pixels == nil || c.Surface == nil {
		t.Fatal(c, e)
	}
	c.Close()
	d, _, e := desktop.ReadSnapshot(ctx, v, frame.SnapshotNative)
	if e != nil || d.Sequence != c.Sequence {
		t.Fatal(d, e)
	}
	hints, ok := d.DamageSince(a.Sequence)
	if !ok || len(hints) != 1 || hints[0] != r {
		t.Fatal(hints, ok)
	}
	d.Close()
	if e = eng.Switch(ctx, desktop.Spec{}); e != nil {
		t.Fatal(e)
	}
	next, _, e := desktop.ReadSnapshot(ctx, v, frame.SnapshotNative)
	if e != nil || next.Sequence <= c.Sequence {
		t.Fatal(next, e)
	}
	next.Close()
	if _, ok = next.DamageSince(c.Sequence); ok {
		t.Fatal("old generation damage leaked")
	}
	if p.released.Load() != 1 {
		t.Fatal("old snapshot lease should still be retained", p.released.Load())
	}
}
