package frame

import (
	"context"
	"image"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnapshotCoherenceOwnership(t *testing.T) {
	var n atomic.Int32
	at := time.Now()
	gpu := testSurface(t, &n, nil)
	p, _ := New(2, 2, 0)
	f := PixelFrame{Buffer: p, Sequence: 3, Time: at, DamageBase: 2, Damage: []image.Rectangle{image.Rect(0, 0, 1, 1)}}
	sf := SurfaceFrame{Surface: gpu, Sequence: 4, Time: at}
	if _, e := NewSnapshot(f, sf); e == nil {
		t.Fatal("mismatched native image")
	}
	sf.Sequence = 3
	snap, e := NewSnapshot(f, sf)
	if e != nil {
		t.Fatal(e)
	}
	if snap.Pixels != p || snap.Surface != gpu {
		t.Fatal("copied pixel/native representation")
	}
	dup, e := snap.Retain()
	if e != nil {
		t.Fatal(e)
	}
	owned := snap.TakeSurfaceFrame()
	snap.Close()
	owned.Close()
	if n.Load() != 0 {
		t.Fatal("released retained copy")
	}
	if e = dup.Surface.Use(context.Background(), func(SurfaceDesc, any) error { return nil }); e != nil {
		t.Fatal(e)
	}
	dup.Close()
	if n.Load() != 1 {
		t.Fatal(n.Load())
	}
}
