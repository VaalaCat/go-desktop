package frame

import (
	"context"
	"errors"
	"image"
	"sync/atomic"
	"testing"
)

func testSurface(t *testing.T, n *atomic.Int32, wait func(context.Context) error) *Surface {
	t.Helper()
	s, err := NewSurface(SurfaceDesc{Kind: SurfaceDMABuf, Format: SurfaceNV12, Size: image.Pt(2, 2)}, uintptr(7), wait, func() { n.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSurfaceStoreRetainsAcrossPublishAndClose(t *testing.T) {
	var released atomic.Int32
	var store SurfaceStore
	first := testSurface(t, &released, nil)
	if err := store.Publish(SurfaceFrame{Surface: first, Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	first.Close()
	snapshot, fresh, err := store.SnapshotSurface(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second := testSurface(t, &released, nil)
	if err := store.Publish(SurfaceFrame{Surface: second, Sequence: 2}); err != nil {
		t.Fatal(err)
	}
	second.Close()
	select {
	case <-fresh:
	default:
		t.Fatal("notification wasn't closed")
	}
	if released.Load() != 0 {
		t.Fatal("released retained frame")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if released.Load() != 1 {
		t.Fatal("expected second release")
	}
	if err := snapshot.Surface.Use(context.Background(), func(_ SurfaceDesc, h any) error {
		if h != uintptr(7) {
			t.Fatal(h)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	snapshot.Close()
	snapshot.Close()
	if released.Load() != 2 {
		t.Fatal("final release")
	}
	if _, err := snapshot.Surface.Retain(); !errors.Is(err, ErrSurfaceReleased) {
		t.Fatal(err)
	}
}

func TestSurfaceUseWaitAndConcurrentRelease(t *testing.T) {
	var released atomic.Int32
	ready := make(chan struct{})
	started := make(chan struct{})
	s := testSurface(t, &released, func(ctx context.Context) error {
		close(started)
		select {
		case <-ready:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() {
		done <- s.Use(context.Background(), func(_ SurfaceDesc, h any) error {
			if released.Load() != 0 {
				return errors.New("premature release")
			}
			return nil
		})
	}()
	<-started
	s.Close()
	if released.Load() != 0 {
		t.Fatal("released before fence")
	}
	close(ready)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if released.Load() != 1 {
		t.Fatal("missing final release")
	}
}

func TestSurfaceCancellationDoesNotInvokeConsumer(t *testing.T) {
	var released atomic.Int32
	s := testSurface(t, &released, func(ctx context.Context) error { return ctx.Err() })
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Use(ctx, func(SurfaceDesc, any) error { t.Fatal("use called"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSurfaceDamageHistoryAndInvalidation(t *testing.T) {
	var released atomic.Int32
	var store SurfaceStore
	defer store.Close()
	r := image.Rect(0, 0, 1, 1)
	publish := func(seq, base uint64, damage []image.Rectangle) {
		f := testSurface(t, &released, nil)
		defer f.Close()
		if e := store.Publish(SurfaceFrame{Surface: f, Sequence: seq, DamageBase: base, Damage: damage}); e != nil {
			t.Fatal(e)
		}
	}
	publish(1, 0, nil)
	list := []image.Rectangle{r}
	publish(2, 1, list)
	list[0] = image.Rect(0, 0, 2, 2) // publisher cannot mutate installed trail
	publish(3, 2, []image.Rectangle{image.Rect(1, 1, 2, 2)})
	f, _, e := store.SnapshotSurface(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	got, ok := f.DamageSince(1)
	if !ok || len(got) != 2 || got[0] != r {
		t.Fatal(got, ok)
	}
	f.Close()
	publish(4, 3, []image.Rectangle{image.Rect(1, 1, 4, 4)})
	f, _, e = store.SnapshotSurface(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if _, ok = f.DamageSince(3); ok {
		t.Fatal("invalid rect became trusted")
	}
}
