package server

import (
	"context"
	"errors"
	"image"
	"net"
	"sync"
	"testing"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	yard "github.com/tailscale/yardparty/rdp"
)

type resizeFixture struct {
	d       *memory.Desktop
	calls   []image.Point
	failure error
}

func (f *resizeFixture) Resize(ctx context.Context, size image.Point) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	f.calls = append(f.calls, size)
	if f.failure != nil {
		return f.failure
	}
	b, e := frame.New(size.X, size.Y, 0)
	if e != nil {
		return e
	}
	return f.d.PublishOwned(b)
}
func newResizeFixture(t *testing.T) *resizeFixture {
	t.Helper()
	b, e := frame.New(640, 360, 0)
	if e != nil {
		t.Fatal(e)
	}
	d, e := memory.NewOwned(b)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { d.Close() })
	return &resizeFixture{d: d}
}
func TestResizeLeaseRestoreAndLateTimer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newResizeFixture(t)
	var controller sync.Mutex
	a := &resizeAdapter{ctx: ctx, source: f.d, target: f, controller: &controller}
	b := &resizeAdapter{ctx: context.Background(), source: f.d, target: f, controller: &controller}
	if e := a.SetSize(801, 450); e == nil || len(f.calls) != 0 {
		t.Fatal("invalid size reached host")
	}
	if e := a.SetSize(800, 450); e != nil {
		t.Fatal(e)
	}
	if e := b.SetSize(1024, 768); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatalf("second session mutated active lease: %v", e)
	}
	cancel()
	if e := a.RestoreSize(); e != nil {
		t.Fatal("restore must work after request context canceled:", e)
	}
	if e := a.SetSize(1024, 768); !errors.Is(e, net.ErrClosed) {
		t.Fatalf("late timer not sealed: %v", e)
	}
	if len(f.calls) != 2 || f.calls[0] != image.Pt(800, 450) || f.calls[1] != image.Pt(640, 360) {
		t.Fatal(f.calls)
	}
	if e := b.SetSize(1024, 768); e != nil {
		t.Fatal("lease not released:", e)
	}
	if e := b.RestoreSize(); e != nil {
		t.Fatal(e)
	}
}
func TestResizeFailureRestoreErrorReported(t *testing.T) {
	f := newResizeFixture(t)
	var controller sync.Mutex
	targetErr := errors.New("fixture resize failure")
	r := &resizeAdapter{ctx: context.Background(), source: f.d, target: f, controller: &controller}
	f.failure = targetErr
	if e := r.SetSize(800, 450); !errors.Is(e, targetErr) {
		t.Fatal(e)
	}
	if e := r.RestoreSize(); !errors.Is(e, targetErr) {
		t.Fatal(e)
	}
	if e := r.RestoreSize(); !errors.Is(e, targetErr) {
		t.Fatal("lost original restore error")
	}
	if !controller.TryLock() {
		t.Fatal("restore failure leaked control lease")
	}
	controller.Unlock()
}
func TestSessionFeatureMatrix(t *testing.T) {
	base := yard.Desktop(&adapter{})
	for i := 0; i < 8; i++ {
		var clip yard.Clipboard
		var resize yard.Resizer
		var pointer yard.PointerSource
		if i&1 != 0 {
			clip = &clipboardAdapter{}
		}
		if i&2 != 0 {
			resize = &resizeAdapter{}
		}
		if i&4 != 0 {
			pointer = &pointerAdapter{}
		}
		d := sessionFeatures(base, clip, resize, pointer)
		_, c := d.(yard.Clipboard)
		_, r := d.(yard.Resizer)
		_, p := d.(yard.PointerSource)
		if c != (clip != nil) || r != (resize != nil) || p != (pointer != nil) {
			t.Fatalf("unexpected method set for %03b: %v %v %v", i, c, r, p)
		}
	}
}
