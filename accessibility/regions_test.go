package accessibility

import (
	"errors"
	"image"
	"testing"
	"time"
)

func TestRegionHintsExplicitProjectionAndFreshness(t *testing.T) {
	now := time.Now()
	tree := Tree{ObservedFrom: now.Add(-10 * time.Millisecond), ObservedUntil: now.Add(10 * time.Millisecond), Coordinates: AXScreenPoints, ExpiresAt: now.Add(time.Second), Elements: []Element{
		{Name: "private title", Ref: "private ref", Role: "AXTextField", Bounds: &Bounds{X: -10, Y: 10, Width: 30, Height: 20}, State: State{Visible: true, Showing: true, Editable: true}},
		{Role: "hidden", Bounds: &Bounds{Width: 1, Height: 1}},
	}}
	project := func(s CoordinateSpace, b Bounds) (image.Rectangle, bool) {
		if s != AXScreenPoints {
			t.Fatal(s)
		}
		return image.Rect(int(b.X)*2, int(b.Y)*2, int(b.X+b.Width)*2, int(b.Y+b.Height)*2), true
	}
	h, e := tree.RegionHints(now, 100*time.Millisecond, image.Rect(0, 0, 100, 100), project)
	if e != nil || len(h) != 1 || h[0].Rect != image.Rect(0, 20, 40, 60) || !h[0].Editable {
		t.Fatal(h, e)
	}
	if _, e = tree.RegionHints(now.Add(200*time.Millisecond), 100*time.Millisecond, image.Rect(0, 0, 100, 100), project); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
	if _, e = tree.RegionHints(now, 100*time.Millisecond, image.Rect(0, 0, 100, 100), nil); !errors.Is(e, ErrLimit) {
		t.Fatal(e)
	}
	tree.ObservedFrom = now.Add(-time.Second)
	if _, e = tree.RegionHints(now, 100*time.Millisecond, image.Rect(0, 0, 100, 100), project); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
}
