package frame

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

func TestCarveTranslationRepairExactEdges(t *testing.T) {
	p, _ := New(1024, 512, 0)
	c, _ := New(1024, 512, 0)
	rng := rand.New(rand.NewSource(1749))
	rng.Read(p.Pix)
	rng.Read(c.Pix)
	r := image.Rect(20, 40, 980, 72)
	inner := image.Rect(31, 43, 980, 72)
	off := image.Pt(-11, -3)
	for y := inner.Min.Y; y < inner.Max.Y; y++ {
		copy(c.Row(y, inner.Min.X, inner.Dx()), p.Row(y+off.Y, inner.Min.X+off.X, inner.Dx()))
	}
	m, sides, ok := carveTranslationRepair(p, c, r, off)
	if !ok || m.Destination != inner || m.Source != inner.Min.Add(off) {
		t.Fatal(m, sides, ok)
	}
	area := m.Destination.Dx() * m.Destination.Dy()
	for _, q := range sides {
		if q.Overlaps(m.Destination) {
			t.Fatal("overlap")
		}
		area += q.Dx() * q.Dy()
	}
	if area != r.Dx()*r.Dy() {
		t.Fatal("incomplete geometry")
	}
}
func TestLongTranslationExactAndDenseFallback(t *testing.T) {
	p, _ := New(1024, 512, 0)
	c, _ := New(1024, 512, 0)
	rng := rand.New(rand.NewSource(1749))
	rng.Read(p.Pix)
	rng.Read(c.Pix)
	region := c.Bounds()
	dst := image.Rect(0, 0, 512, 480)
	off := image.Pt(512, 17)
	for y := dst.Min.Y; y < dst.Max.Y; y++ {
		copy(c.Row(y, dst.Min.X, dst.Dx()), p.Row(y+off.Y, dst.Min.X+off.X, dst.Dx()))
	}
	d, m, r, ok := PlanLongTranslation(p, c, region, 256)
	if !ok || len(m) == 0 {
		t.Fatal("long motion not found")
	}
	v := p.Clone()
	for _, m := range m {
		for y := 0; y < m.Destination.Dy(); y++ {
			copy(v.Row(m.Destination.Min.Y+y, m.Destination.Min.X, m.Destination.Dx()), p.Row(m.Source.Y+y, m.Source.X, m.Destination.Dx()))
		}
	}
	for _, q := range r {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			copy(v.Row(y, q.Min.X, q.Dx()), c.Row(y, q.Min.X, q.Dx()))
		}
	}
	if !bytes.Equal(v.Pix, c.Pix) {
		t.Fatal("not exact")
	}
	for i, q := range d {
		for _, z := range d[:i] {
			if q.Overlaps(z) {
				t.Fatal("overlap")
			}
		}
	}
	random, _ := New(1024, 512, 0)
	rng.Read(random.Pix)
	if _, _, _, ok := PlanLongTranslation(p, random, region, 256); ok {
		t.Fatal("random false match")
	}
}
