package frame

import (
	"bytes"
	"image"
	"testing"
)

func TestCoarseTranslationExactDrag(t *testing.T) {
	size := image.Pt(640, 480)
	background, _ := New(size.X, size.Y, 0)
	for y := 0; y < size.Y; y++ {
		for x := 0; x < size.X; x++ {
			p := background.Row(y, x, 1)
			p[0], p[1], p[2], p[3] = byte((x*y+x*3)&255), byte(y*13+x*5), byte(x*11+y*7), 255
		}
	}
	panel, _ := New(300, 200, 0)
	for y := 0; y < panel.Height; y++ {
		for x := 0; x < panel.Width; x++ {
			p := panel.Row(y, x, 1)
			p[0], p[1], p[2], p[3] = byte(x*x+y*5), byte(x*7+y*y), byte(x*13+y*17), 255
		}
	}
	render := func(pos image.Point) *Buffer {
		b := background.Clone()
		for y := 0; y < panel.Height; y++ {
			copy(b.Row(pos.Y+y, pos.X, panel.Width), panel.Row(y, 0, panel.Width))
		}
		return b
	}
	previous, current := render(image.Pt(110, 120)), render(image.Pt(121, 123))
	damage, copies, repairs, ok := PlanCoarseTranslation(previous, current, nil, 256)
	if !ok || len(copies) == 0 {
		t.Fatal("no diagonal motion found")
	}
	got := previous.Clone()
	for _, c := range copies {
		if c.Source.Sub(c.Destination.Min) != image.Pt(-11, -3) {
			t.Fatalf("unexpected motion %v", c)
		}
		for y := 0; y < c.Destination.Dy(); y++ {
			copy(got.Row(c.Destination.Min.Y+y, c.Destination.Min.X, c.Destination.Dx()), previous.Row(c.Source.Y+y, c.Source.X, c.Destination.Dx()))
		}
	}
	for _, r := range repairs {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(got.Row(y, r.Min.X, r.Dx()), current.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !bytes.Equal(got.Pix, current.Pix) {
		t.Fatal("inexact reconstruction")
	}
	for i, r := range damage {
		for _, s := range damage[:i] {
			if r.Overlaps(s) {
				t.Fatal("overlapping damage")
			}
		}
	}
	if _, _, _, ok = PlanCoarseTranslation(previous, current, nil, 1); ok {
		t.Fatal("limit ignored")
	}
}

func TestCoarseTranslationNoMotion(t *testing.T) {
	a, _ := New(512, 512, 0)
	b := a.Clone()
	if _, _, _, ok := PlanCoarseTranslation(a, b, nil, 256); ok {
		t.Fatal("unchanged frame gave motion")
	}
}
