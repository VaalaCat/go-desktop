package darwin

import (
	"image"
	"testing"
)

func TestCursorDisplayOrientedGeometry(t *testing.T) {
	for _, angle := range []float64{0, 90, 180, 270, -90} {
		var g cursorGeometry
		p, xs, ys, e := g.mapPoint(image.Pt(1200, 1600), -600, -100, 600, 800, angle, -550, 20)
		if e != nil || p != image.Pt(100, 240) || xs != 2 || ys != 2 {
			t.Fatal(angle, p, xs, ys, e)
		}
		// The half-open boundary outside the monitor stays outside.
		p, _, _, e = g.mapPoint(image.Pt(1200, 1600), -600, -100, 600, 800, angle, 0, 20)
		if e != nil || p.In(image.Rect(0, 0, 1200, 1600)) {
			t.Fatal(p, e)
		}
		if _, _, _, e = g.mapPoint(image.Pt(1200, 1600), -600, -100, 600, 800, angle+90, -550, 20); e == nil {
			t.Fatal("rotation generation changed without reopen")
		}
	}
}
func TestCursorRejectsRawPanelAspect(t *testing.T) {
	var g cursorGeometry
	if _, _, _, e := g.mapPoint(image.Pt(1600, 1200), 0, 0, 600, 800, 90, 12, 12); e == nil {
		t.Fatal("mismatched panel orientation")
	}
}
