package rdp

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

func TestSharedWindowMotion(t *testing.T) {
	rng := rand.New(rand.NewSource(1749))
	bg := &Frame{Width: 1024, Height: 768, Stride: 4096, Pix: make([]byte, 1024*768*4)}
	rng.Read(bg.Pix)
	panel := make([]byte, 480*320*4)
	rng.Read(panel)
	render := func(p image.Point) *Frame {
		b := &Frame{Width: bg.Width, Height: bg.Height, Stride: bg.Stride, Pix: append([]byte(nil), bg.Pix...)}
		for y := 0; y < 320; y++ {
			i := (p.Y+y)*b.Stride + p.X*4
			copy(b.Pix[i:i+480*4], panel[y*480*4:(y+1)*480*4])
		}
		return b
	}
	pos, off := image.Pt(100, 120), image.Pt(11, 3)
	a, b := render(pos), render(pos.Add(off))
	r := image.Rectangle{Min: pos, Max: pos.Add(image.Pt(480, 320))}
	b.DirtyValid = true
	b.Dirty = []image.Rectangle{r.Union(r.Add(off))}
	m, ok := inferWindowMove(a, b)
	if !ok || m.Src.Sub(m.Dst.Min) != off.Mul(-1) {
		t.Fatal(m, ok)
	}
	a.ApplyMove(m)
	for _, q := range changedPlanarRects(a, b) {
		for y := q.Min.Y; y < q.Max.Y; y++ {
			i := y*a.Stride + q.Min.X*4
			copy(a.Pix[i:i+q.Dx()*4], b.Pix[i:i+q.Dx()*4])
		}
	}
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("copy plus repairs mismatched")
	}
	b.DirtyValid = false
	if _, ok := inferWindowMove(a, b); ok {
		t.Fatal("accepted unknown damage")
	}
}

func TestSharedGFXCopyWithoutDamageHints(t *testing.T) {
	const w, h = 800, 600
	rng := rand.New(rand.NewSource(1749))
	mk := func() *Frame { return &Frame{Width: w, Height: h, Stride: w * 4, Pix: make([]byte, w*h*4)} }
	a, b := mk(), mk()
	rng.Read(a.Pix)
	// Vertical document movement; the new bottom strip is not a copy.
	off := 20
	copy(b.Pix, a.Pix[off*a.Stride:])
	rng.Read(b.Pix[(h-off)*b.Stride:])
	var planner gfxMotionPlanner
	moves := inferGFXCopies(&planner, a, b, changedPlanarRects(a, b))
	if len(moves) == 0 {
		t.Fatal("no verified GFX scroll")
	}
	for _, m := range moves {
		if m.Src.Sub(m.Dst.Min) != image.Pt(0, off) {
			t.Fatal(m)
		}
		a.ApplyMove(m)
	}
	for _, r := range changedPlanarRects(a, b) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			i := y*a.Stride + r.Min.X*4
			copy(a.Pix[i:i+r.Dx()*4], b.Pix[i:i+r.Dx()*4])
		}
	}
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("inferred GFX scroll plus repair not exact")
	}
}
