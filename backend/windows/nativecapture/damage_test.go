package nativecapture

import (
	"context"
	"image"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

func TestDXGIMoveAndDirtyReadFinalDestination(t *testing.T) {
	size := image.Pt(8, 4)
	store := cpustore.NewStore(32)
	if e := store.PublishOwnedBGRA(make([]byte, 8*4*4), 8, 4, time.Now()); e != nil {
		t.Fatal(e)
	}
	old, _, _ := store.Snapshot(context.Background())
	move := MoveRect{Source: image.Pt(0, 0), Destination: image.Rect(1, 0, 4, 2)} // overlaps source
	rects, ok := planDXGIDamage(size, []MoveRect{move}, []image.Rectangle{image.Rect(3, 1, 5, 2)})
	if !ok || len(rects) != 2 {
		t.Fatalf("invalid plan %v", rects)
	}
	// The incoming native texture contains final moved+dirty pixels. Only
	// output destination/readback is needed; no invalid overlapping replay.
	native := make([]byte, 36*4)
	for _, r := range rects {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				native[y*36+x*4] = byte(x + y + 1)
			}
		}
	}
	unmapped := false
	patches, e := copyReadback(size, rects, func() (mappedReadback, error) {
		return mappedReadback{bytes: native, stride: 36, unmap: func() { unmapped = true; clear(native) }}, nil
	})
	if e != nil || !unmapped {
		t.Fatalf("mapping retained: %v %v", unmapped, e)
	}
	if e = store.PublishPatches(patches, time.Now()); e != nil {
		t.Fatal(e)
	}
	next, _, _ := store.Snapshot(context.Background())
	if next.Sequence != old.Sequence+1 || next.Buffer.Row(1, 4, 1)[0] != 6 || next.Buffer.Row(0, 1, 1)[0] != 2 || old.Buffer.Row(0, 1, 1)[0] != 0 {
		t.Fatal("move/dirty final snapshot incorrect or old snapshot mutated")
	}
}
func TestDXGIMetadataRejectsWholeBatchOnInvalidMoveOrBudget(t *testing.T) {
	size := image.Pt(8, 4)
	for _, m := range []MoveRect{
		{Source: image.Pt(-1, 0), Destination: image.Rect(1, 0, 4, 2)},
		{Source: image.Pt(7, 0), Destination: image.Rect(1, 0, 4, 2)},
		{Source: image.Pt(0, 0), Destination: image.Rect(7, 0, 9, 2)},
		{Source: image.Pt(0, 0), Destination: image.Rect(0, 0, 8, 4)},
	} {
		if r, ok := planDXGIDamage(size, []MoveRect{m}, []image.Rectangle{image.Rect(0, 0, 1, 1)}); ok || len(r) != 0 {
			t.Fatalf("trusted bad metadata: %v", r)
		}
	}
	if _, ok := planDXGIDamage(size, nil, make([]image.Rectangle, maxDXGIRegions+1)); ok {
		t.Fatal("accepted excessive metadata")
	}
	if _, ok := planDXGIDamage(size, nil, nil); ok {
		t.Fatal("accepted empty metadata")
	}
}
func TestDXGIReconciliationAndStagingRelease(t *testing.T) {
	now := time.Now()
	var b damageBaseline
	if !b.needsFull(now) {
		t.Fatal("no first full")
	}
	b.full(now)
	if b.needsFull(now) {
		t.Fatal("immediate redundant full")
	}
	for i := 0; i < dxgiReconcileFrames; i++ {
		b.patch()
	}
	if !b.needsFull(now) {
		t.Fatal("missing count full")
	}
	b.full(now)
	if !b.needsFull(now.Add(dxgiReconcileInterval)) {
		t.Fatal("missing periodic full")
	}
	unmapped := false
	_, e := copyReadback(image.Pt(2, 2), []image.Rectangle{image.Rect(1, 0, 2, 1)}, func() (mappedReadback, error) {
		return mappedReadback{bytes: []byte{1, 2, 3, 4}, stride: 4, unmap: func() { unmapped = true }}, nil
	})
	if e == nil || !unmapped {
		t.Fatal("invalid staging layout did not unmap")
	}
}

func TestLazyReadbackPlanSkippedNativeSnapshots(t *testing.T) {
	size := image.Pt(1920, 1080)
	now := time.Now()
	b := damageBaseline{lastFull: now}
	r1, r2 := image.Rect(2, 5, 44, 32), image.Rect(16, 16, 55, 47)
	trail := frame.ExtendDamageTrail(nil, 1, 2, []image.Rectangle{r1})
	trail = frame.ExtendDamageTrail(trail, 2, 3, []image.Rectangle{r2})
	f := frame.SurfaceFrame{Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{r2}, DamageTrail: trail}
	p := lazyReadbackPlan(size, 1, f, b, now)
	if p.full || len(p.rects) != 2 || p.rects[0] != r1 || p.rects[1] != r2 {
		t.Fatal(p)
	}
	if p = lazyReadbackPlan(size, 2, f, b, now); p.full || len(p.rects) != 1 {
		t.Fatal(p)
	}
	if p = lazyReadbackPlan(size, 0, f, b, now); !p.full {
		t.Fatal(p)
	}
	if p = lazyReadbackPlan(size, 1, f, b, now.Add(3*time.Second)); !p.full || !p.reconcile {
		t.Fatal(p)
	}
	f.DamageTrail = nil
	if p = lazyReadbackPlan(size, 1, f, b, now); !p.full || !p.fallback {
		t.Fatal(p)
	}
	f.Damage = []image.Rectangle{{Max: size}}
	if p = lazyReadbackPlan(size, 2, f, b, now); !p.full || !p.fallback {
		t.Fatal(p)
	}
}

func TestNativeDirtyCoverageConservative(t *testing.T) {
	size := image.Pt(100, 100)
	for _, tc := range []struct {
		name  string
		moves []MoveRect
		dirty []image.Rectangle
		want  uint64
		ok    bool
	}{
		{"full", nil, []image.Rectangle{image.Rect(0, 0, 100, 100)}, 10000, true},
		{"disjoint", nil, []image.Rectangle{image.Rect(0, 0, 50, 100), image.Rect(50, 0, 100, 100)}, 10000, true},
		{"overlap", nil, []image.Rectangle{image.Rect(0, 0, 60, 100), image.Rect(50, 0, 100, 100)}, 0, false},
		{"move", []MoveRect{{Destination: image.Rect(0, 0, 100, 80)}}, []image.Rectangle{image.Rect(0, 80, 100, 100)}, 0, false},
		{"outside", nil, []image.Rectangle{image.Rect(0, 0, 101, 100)}, 0, false},
		{"unknown", nil, nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ok := denseDirtyCoverage(size, tc.moves, tc.dirty)
			if a != tc.want || ok != tc.ok {
				t.Fatal(a, ok)
			}
		})
	}
}
