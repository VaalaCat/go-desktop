package desktop_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestWaitNextNeverReturnsCachedFrame(t *testing.T) {
	b, _ := frame.New(4, 4, 0)
	d, _ := memory.New(b)
	defer d.Close()
	first, _, e := desktop.ReadPixels(context.Background(), d)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	f, _, e := desktop.WaitNextPixels(ctx, d, first.Sequence)
	if !errors.Is(e, context.DeadlineExceeded) || f.Buffer != nil {
		t.Fatal(f, e)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	b.Pix[0] = 23
	go d.Publish(b)
	next, _, e := desktop.WaitNextPixels(ctx2, d, first.Sequence)
	if e != nil || next.Sequence <= first.Sequence || next.Buffer.Row(0, 0, 1)[0] != 23 {
		t.Fatal(next, e)
	}
}

type mismatchSource struct {
	*memory.Desktop
	released int
}

func (d *mismatchSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	f, ch, err := d.Snapshot(ctx)
	if err != nil {
		return frame.SurfaceFrame{}, ch, err
	}
	s, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Format: frame.SurfaceBGRA, Size: f.Buffer.Bounds().Size()}, 4, nil, func() { d.released++ })
	return frame.SurfaceFrame{Surface: s, Sequence: f.Sequence, Time: f.Time.Add(time.Second)}, ch, e
}
func TestReadVisualRejectsCoincidentalSequence(t *testing.T) {
	b, _ := frame.New(4, 4, 0)
	d, _ := memory.New(b)
	defer d.Close()
	s := &mismatchSource{Desktop: d}
	p, v, ch, e := desktop.ReadVisual(context.Background(), s)
	if e != nil || p.Buffer == nil || v.Surface != nil || ch == nil || s.released != 1 {
		t.Fatal(e, p.Sequence, v.Sequence, s.released)
	}
}
