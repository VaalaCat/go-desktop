package frame

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

func TestEnvelopeTranslationExactAndRejectsWrongHint(t *testing.T) {
	p, _ := New(960, 640, 0)
	rng := rand.New(rand.NewSource(1749))
	rng.Read(p.Pix)
	c := p.Clone()
	r := image.Rect(40, 60, 800, 580)
	off := image.Pt(-11, -3)
	inner := r.Intersect(r.Sub(off))
	for y := inner.Min.Y; y < inner.Max.Y; y++ {
		copy(c.Row(y, inner.Min.X, inner.Dx()), p.Row(y+off.Y, inner.Min.X+off.X, inner.Dx()))
	}
	rng.Read(c.Row(r.Min.Y, r.Min.X, r.Dx()))
	d, m, rs, ok := PlanEnvelopeTranslation(p, c, r, off, 32)
	if !ok || len(d) != 1 || len(m) != 1 || m[0].Destination != inner {
		t.Fatal(d, m, ok)
	}
	v := p.Clone()
	for _, m := range m {
		for y := 0; y < m.Destination.Dy(); y++ {
			copy(v.Row(m.Destination.Min.Y+y, m.Destination.Min.X, m.Destination.Dx()), p.Row(m.Source.Y+y, m.Source.X, m.Destination.Dx()))
		}
	}
	for _, q := range rs {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			copy(v.Row(y, q.Min.X, q.Dx()), c.Row(y, q.Min.X, q.Dx()))
		}
	}
	if !bytes.Equal(v.Pix, c.Pix) {
		t.Fatal("not exact")
	}
	for _, wrong := range []image.Point{{-10, -3}, {1, 1}, {0, 0}, {10000, 10000}} {
		if _, _, _, ok := PlanEnvelopeTranslation(p, c, r, wrong, 32); ok {
			t.Fatal("bad hint accepted", wrong)
		}
	}
	c.Row(inner.Min.Y+5, inner.Min.X+3, 1)[3] ^= 1
	if _, _, _, ok := PlanEnvelopeTranslation(p, c, r, off, 32); ok {
		t.Fatal("interior mismatch accepted")
	}
}

func TestPredictedWindowMoveRequiresOutsideProof(t *testing.T) {
	bg, _ := New(1024, 768, 0)
	panel, _ := New(480, 320, 0)
	rng := rand.New(rand.NewSource(1750))
	rng.Read(bg.Pix)
	rng.Read(panel.Pix)
	render := func(p image.Point) *Buffer {
		b := bg.Clone()
		for y := 0; y < panel.Height; y++ {
			copy(b.Row(p.Y+y, p.X, panel.Width), panel.Row(y, 0, panel.Width))
		}
		return b
	}
	start := image.Pt(110, 90)
	motion := image.Pt(11, 3)
	middle := start.Add(motion)
	end := middle.Add(motion)
	prev, cur := render(middle), render(end)
	prior := CopyRegion{Destination: image.Rectangle{Min: middle, Max: middle.Add(panel.Bounds().Size())}, Source: start}
	_, copies, repairs, ok := PlanPredictedWindowMove(prev, cur, prior, 32)
	if !ok || len(copies) != 1 {
		t.Fatal(ok, copies)
	}
	got := prev.Clone()
	for _, m := range copies {
		for y := 0; y < m.Destination.Dy(); y++ {
			copy(got.Row(m.Destination.Min.Y+y, m.Destination.Min.X, m.Destination.Dx()), prev.Row(m.Source.Y+y, m.Source.X, m.Destination.Dx()))
		}
	}
	for _, q := range repairs {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			copy(got.Row(y, q.Min.X, q.Dx()), cur.Row(y, q.Min.X, q.Dx()))
		}
	}
	if !bytes.Equal(got.Pix, cur.Pix) {
		t.Fatal("not exact")
	}
	cur.Row(0, 0, 1)[3] ^= 1
	if _, _, _, ok = PlanPredictedWindowMove(prev, cur, prior, 32); ok {
		t.Fatal("unrelated outside change was ignored")
	}
}
