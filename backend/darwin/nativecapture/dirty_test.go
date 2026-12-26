package nativecapture

import (
	"bytes"
	"context"
	"errors"
	"image"
	"math"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

func TestDirtyRectPlanFallbackAndConservativeRounding(t *testing.T) {
	size := image.Pt(20, 20)
	r, ok := planDirtyRects(size, []dirtyRect{{X: 1.2, Y: 2.3, W: 3.5, H: 4.1}, {X: 12, Y: 12, W: 2, H: 2}})
	if !ok || len(r) != 2 || r[0] != image.Rect(1, 2, 5, 7) || r[1] != image.Rect(12, 12, 14, 14) {
		t.Fatalf("conservative rects: %v %v", r, ok)
	}
	for _, invalid := range [][]dirtyRect{
		nil, {}, {{X: -0.1, Y: 1, W: 2, H: 2}}, {{X: 19, Y: 0, W: 2, H: 2}}, {{X: 0, Y: 0, W: 0, H: 1}},
		{{X: 1, Y: 1, W: math.NaN(), H: 1}}, {{X: math.Inf(1), Y: 1, W: 1, H: 1}},
		{{X: 0, Y: 0, W: 20, H: 20}}, make([]dirtyRect, maxDirtyRects+1),
		{{X: 0, Y: 0, W: 2, H: 2}, {X: 99, Y: 99, W: 2, H: 2}}, // entire batch must fail
	} {
		if r, ok := planDirtyRects(size, invalid); ok || len(r) != 0 {
			t.Fatalf("trusted invalid/dense metadata: %v %v", r, ok)
		}
	}
}

func TestDirtyBaselineForcesFullAfterLossAndPeriodic(t *testing.T) {
	var b dirtyBaseline
	now := time.Now()
	if !b.needsFull(now) {
		t.Fatal("first frame wasn't full")
	}
	b.full(now)
	if b.needsFull(now.Add(time.Millisecond)) {
		t.Fatal("unexpected full")
	}
	b.lost()
	if !b.needsFull(now.Add(time.Millisecond)) {
		t.Fatal("lost sample did not force full")
	}
	b.full(now)
	if !b.needsFull(now.Add(dirtyReconcileInterval)) {
		t.Fatal("time reconciliation absent")
	}
	b.full(now)
	for i := 0; i < maxDirtySamples; i++ {
		b.partial()
	}
	if !b.needsFull(now.Add(time.Millisecond)) {
		t.Fatal("count reconciliation absent")
	}
}

func TestDirtyPatchCopiesOwnedAndReconcilesWrongHint(t *testing.T) {
	size := image.Pt(8, 4)
	store := cpustore.NewStore(32)
	native := make([]byte, 36*4) // 32 visible bytes per row + padding
	toPixel := func(x, y int, b byte) { native[y*36+x*4] = b }
	copyFull := func() []byte {
		m := func() (mappedBGRA, error) {
			return mappedBGRA{bytes: native, stride: 36, release: func() error { return nil }}, nil
		}
		p, e := copyMappedBGRA(size, m)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	if e := store.PublishOwnedBGRA(copyFull(), 8, 4, time.Now()); e != nil {
		t.Fatal(e)
	}
	before, _, e := store.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	toPixel(3, 1, 77)
	toPixel(1, 3, 99) // metadata erroneously omits the latter
	patches, e := copyMappedPatches(size, []image.Rectangle{image.Rect(3, 1, 4, 2)}, func() (mappedBGRA, error) {
		return mappedBGRA{bytes: native, stride: 36, release: func() error { toPixel(3, 1, 123); return nil }}, nil
	})
	if e != nil || len(patches) != 1 || patches[0].Pix[0] != 77 || !patches[0].Owned {
		t.Fatalf("borrowed or incorrect patch: %v %v", patches, e)
	}
	toPixel(3, 1, 77)
	if e = store.PublishPatches(patches, time.Now()); e != nil {
		t.Fatal(e)
	}
	next, _, e := store.Snapshot(context.Background())
	if e != nil || next.Buffer.Row(1, 3, 1)[0] != 77 || next.Buffer.Row(3, 1, 1)[0] != 0 || before.Buffer.Row(1, 3, 1)[0] != 0 {
		t.Fatal("immutable patch baseline incorrect")
	}
	// Periodic full reconciliation restores a legitimate pixel omitted by
	// wrong driver metadata without mutating previously delivered snapshots.
	full := copyFull()
	if e = store.PublishOwnedBGRA(full, 8, 4, time.Now()); e != nil {
		t.Fatal(e)
	}
	reconciled, _, e := store.Snapshot(context.Background())
	if e != nil || reconciled.Buffer.Row(3, 1, 1)[0] != 99 || next.Buffer.Row(3, 1, 1)[0] != 0 || !bytes.Equal(reconciled.Buffer.Pix, full) {
		t.Fatal("full reconciliation failed")
	}
}

func TestDirtyPatchUnlockErrorDoesNotEscape(t *testing.T) {
	unlockErr := errors.New("unlock failed")
	patches, e := copyMappedPatches(image.Pt(2, 2), []image.Rectangle{image.Rect(0, 0, 1, 1)}, func() (mappedBGRA, error) {
		return mappedBGRA{bytes: make([]byte, 16), stride: 8, release: func() error { return unlockErr }}, nil
	})
	if patches != nil || !errors.Is(e, unlockErr) {
		t.Fatalf("unreleased patch result: %v %v", patches, e)
	}
}

func TestSurfaceReadbackPlanRequiresExactRawTrail(t *testing.T) {
	size := image.Pt(100, 100)
	now := time.Now()
	var b dirtyBaseline
	b.full(now)
	r1, r2 := image.Rect(0, 0, 10, 10), image.Rect(20, 20, 30, 30)
	trail := frame.ExtendDamageTrail(nil, 1, 2, []image.Rectangle{r1})
	trail = frame.ExtendDamageTrail(trail, 2, 3, []image.Rectangle{r2})
	f := frame.SurfaceFrame{Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{r2}, DamageTrail: trail}
	p := planSurfaceReadback(size, 1, f, b, now)
	if p.full || len(p.rects) != 2 {
		t.Fatal(p)
	}
	if p := planSurfaceReadback(size, 2, f, b, now); p.full || len(p.rects) != 1 || p.rects[0] != r2 {
		t.Fatal(p)
	}
	if p := planSurfaceReadback(size, 1, f, b, now.Add(3*time.Second)); !p.full || !p.reconcile {
		t.Fatal(p)
	}
	f.DamageTrail = nil
	if p := planSurfaceReadback(size, 1, f, b, now); !p.full || !p.fallback {
		t.Fatal(p)
	}
	f.Damage = []image.Rectangle{image.Rect(0, 0, 99, 99)}
	if p := planSurfaceReadback(size, 2, f, b, now); !p.full || !p.fallback {
		t.Fatal(p)
	}
}
