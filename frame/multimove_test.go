package frame

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

func TestMultiTranslationDisjointMotions(t *testing.T) {
	const w, h = 512, 384
	before, _ := New(w, h, 0)
	after, _ := New(w, h, 0)
	rng := rand.New(rand.NewSource(1749))
	rng.Read(before.Pix)
	rng.Read(after.Pix)
	left := image.Rect(0, 0, w/2, h-13)
	right := image.Rect(w/2+17, 9, w, h)
	for _, m := range []CopyRegion{{left, left.Min.Add(image.Pt(0, 13))}, {right, right.Min.Add(image.Pt(-17, -9))}} {
		for y := 0; y < m.Destination.Dy(); y++ {
			copy(after.Row(m.Destination.Min.Y+y, m.Destination.Min.X, m.Destination.Dx()), before.Row(m.Source.Y+y, m.Source.X, m.Destination.Dx()))
		}
	}
	d, c, r, ok := PlanMultiTranslation(before, after, nil, 256)
	if !ok {
		t.Fatal("mixed motions not found")
	}
	expected := before.Clone()
	offsets := map[image.Point]bool{}
	for _, m := range c {
		offsets[m.Source.Sub(m.Destination.Min)] = true
		for y := 0; y < m.Destination.Dy(); y++ {
			copy(expected.Row(m.Destination.Min.Y+y, m.Destination.Min.X, m.Destination.Dx()), before.Row(m.Source.Y+y, m.Source.X, m.Destination.Dx()))
		}
	}
	if len(offsets) < 2 {
		t.Fatal(offsets)
	}
	for _, q := range r {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			copy(expected.Row(y, q.Min.X, q.Dx()), after.Row(y, q.Min.X, q.Dx()))
		}
	}
	if !bytes.Equal(expected.Pix, after.Pix) {
		t.Fatal("missing repair")
	}
	for i, q := range d {
		for _, z := range d[:i] {
			if q.Overlaps(z) {
				t.Fatal("overlapping regions")
			}
		}
	}
	_, hinted, repair, ok := PlanMultiTranslationFrom(before, after, nil, 256, []image.Point{{Y: 13}, {X: -17, Y: -9}})
	if !ok {
		t.Fatal("verified prior vectors were discarded")
	}
	hintedFrame := before.Clone()
	for _, m := range hinted {
		for y := 0; y < m.Destination.Dy(); y++ {
			copy(hintedFrame.Row(m.Destination.Min.Y+y, m.Destination.Min.X, m.Destination.Dx()), before.Row(m.Source.Y+y, m.Source.X, m.Destination.Dx()))
		}
	}
	for _, q := range repair {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			copy(hintedFrame.Row(y, q.Min.X, q.Dx()), after.Row(y, q.Min.X, q.Dx()))
		}
	}
	if !bytes.Equal(hintedFrame.Pix, after.Pix) {
		t.Fatal("hinted plan lost pixels")
	}
	if _, _, _, ok = PlanMultiTranslationFrom(before, after, nil, 256, []image.Point{{X: 31, Y: 29}, {X: 24, Y: 19}}); ok {
		t.Fatal("stale vectors treated as proof")
	}
	if _, _, _, ok = PlanMultiTranslation(before, after, nil, 1); ok {
		t.Fatal("exceeded cap")
	}
	random, _ := New(w, h, 0)
	rng.Read(random.Pix)
	if _, _, _, ok = PlanMultiTranslation(before, random, nil, 256); ok {
		t.Fatal("false motion")
	}
}
