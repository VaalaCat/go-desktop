package frame

import (
	"bytes"
	"image"
	"testing"
)

func TestSparseHintsDisjointExact(t *testing.T) {
	a, _ := New(512, 384, 0)
	b := a.Clone()
	hints := []image.Rectangle{image.Rect(1, 2, 15, 22), image.Rect(470, 350, 480, 370)}
	for _, r := range hints {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for i := range b.Row(y, r.Min.X, r.Dx()) {
				b.Row(y, r.Min.X, r.Dx())[i] = 255
			}
		}
	}
	got := DiffRects(a, b, hints, 256)
	candidate := a.Clone()
	for _, r := range got {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(candidate.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !bytes.Equal(candidate.Pix, b.Pix) {
		t.Fatal("did not reproduce exact pixels")
	}
	if len(got) != 2 {
		t.Fatal(got)
	}
}
func BenchmarkSparseHints4K(b *testing.B) {
	a, _ := New(3840, 2160, 0)
	c := a.Clone()
	hints := []image.Rectangle{image.Rect(0, 0, 16, 16), image.Rect(3520, 1960, 3840, 2160)}
	for _, r := range hints {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := c.Row(y, r.Min.X, r.Dx())
			for i := range row {
				row[i] = byte(i + y)
			}
		}
	}
	union := hints[0].Union(hints[1])
	for _, v := range []struct {
		name string
		h    []image.Rectangle
	}{{"union", []image.Rectangle{union}}, {"sparse", hints}} {
		b.Run(v.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if DiffRects(a, c, v.h, 256) == nil {
					b.Fatal("refinement")
				}
			}
		})
	}
}
