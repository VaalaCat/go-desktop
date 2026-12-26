package cursor

import (
	"context"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

func TestPollerLazyAndClose(t *testing.T) {
	var n atomic.Int32
	shape := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	p := New(func() (desktop.Cursor, error) {
		return desktop.Cursor{Visible: true, Shape: shape, Position: image.Pt(int(n.Add(1)), 0), ShapeID: 1}, nil
	})
	if n.Load() != 0 {
		t.Fatal("new cursor polled before consumption")
	}
	first, ch, e := p.Snapshot(context.Background())
	if e != nil || first.Shape != shape || first.Position.X != 1 {
		t.Fatal(first, e)
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("no cursor notification")
	}
	second, ch, e := p.Snapshot(context.Background())
	if e != nil || second.Shape != shape || second.Position.X <= first.Position.X {
		t.Fatal(second, e)
	}
	p.Close()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("close did not wake cursor consumers")
	}
	if _, _, e = p.Snapshot(context.Background()); e == nil {
		t.Fatal("closed poller returned data")
	}
}
