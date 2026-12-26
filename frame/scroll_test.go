package frame

import (
	"bytes"
	"image"
	"testing"
)

func scrollFixture(t testing.TB, w, h int) (*Buffer, *Buffer) {
	t.Helper()
	a, e := New(w, h, 0)
	if e != nil {
		t.Fatal(e)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := a.Row(y, x, 1)
			p[0] = byte(x + y*3)
			p[1] = byte(y*x + y/7)
			p[2] = byte(y + x/17)
			p[3] = 255
		}
	}
	b := a.Clone()
	for y := 0; y < h-16; y++ {
		copy(b.Row(y, 0, w), a.Row(y+16, 0, w))
	}
	for y := h - 16; y < h; y++ {
		row := b.Row(y, 0, w)
		for i := 0; i < len(row); i += 4 {
			copy(row[i:i+4], []byte{5, 9, 17, 255})
		}
	}
	b.Row(32, 16, 1)[0] ^= 255 // small non-matching mark amidst moved rectangle
	return a, b
}
func TestCoarseScrollExactAndFallback(t *testing.T) {
	a, b := scrollFixture(t, 1024, 768)
	damage, copies, repair, ok := PlanCoarseScroll(a, b, nil, 256)
	if !ok || len(damage) != 1 || len(copies) == 0 {
		t.Fatal(ok, damage, copies, repair)
	}
	out := a.Clone()
	for _, c := range copies {
		r := c.Destination
		for y := 0; y < r.Dy(); y++ {
			copy(out.Row(r.Min.Y+y, r.Min.X, r.Dx()), a.Row(c.Source.Y+y, c.Source.X, r.Dx()))
		}
	}
	for _, r := range repair {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !bytes.Equal(out.Pix, b.Pix) {
		t.Fatal("coarse plan lost pixel")
	}
	if _, _, _, ok = PlanCoarseScroll(a, b, []image.Rectangle{image.Rect(0, 0, 64, 64)}, 256); ok {
		t.Fatal("paid scroll plan for small update")
	}
}
func Benchmark4KScrollPlan(b *testing.B) {
	a, z := scrollFixture(b, 3840, 2160)
	b.Run("fine-then-copy", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			d := DiffRects(a, z, nil, 256)
			PlanVerticalCopies(a, z, d, 256)
		}
	})
	b.Run("coarse-verified", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _, _, ok := PlanCoarseScroll(a, z, nil, 256)
			if !ok {
				b.Fatal("no plan")
			}
		}
	})
}

func TestCompactedScrollHintsCoverAllDamage(t *testing.T) {
	b := image.Rect(0, 0, 1920, 1080)
	hints := []image.Rectangle{image.Rect(64, 64, 1856, 80), image.Rect(64, 80, 1856, 1016), image.Rect(2, 4, 34, 12), image.Rect(64, 65, 1856, 1015)}
	got := compactScrollHints(hints, b)
	if len(got) != 2 {
		t.Fatal(got)
	}
	for _, r := range hints {
		covered := false
		for _, q := range got {
			if r.In(q) {
				covered = true
			}
		}
		if !covered {
			t.Fatal(r, got)
		}
	}
	if got[0].Overlaps(got[1]) {
		t.Fatal(got)
	}
}

// A real UI/document often consists of flat colored stripes; sampling the
// center of each stripe aliases many offsets. Transition anchors must find
// a coherent span, not dozens of narrow alternating copy/fill bands.
func TestVerticalTransitionsChooseWholeScroll(t *testing.T) {
	a, _ := New(1920, 1080, 0)
	for y := 0; y < a.Height; y++ {
		for x := 0; x < a.Width; x++ {
			p := a.Row(y, x, 1)
			n := y / 16
			p[0], p[1], p[2], p[3] = byte(n*19), byte(n*47), byte(n*73), 255
		}
	}
	b := a.Clone()
	for y := 0; y < b.Height-16; y++ {
		copy(b.Row(y, 0, b.Width), a.Row(y+16, 0, b.Width))
	}
	for y := b.Height - 16; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			copy(b.Row(y, x, 1), []byte{7, 31, 88, 255})
		}
	}
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			copy(b.Row(y, x, 1), []byte{77, 9, 31, 255})
		}
	}
	moved, repair := PlanVerticalCopies(a, b, []image.Rectangle{b.Bounds()}, 256)
	if len(moved) != 1 || moved[0].Source.Y-moved[0].Destination.Min.Y != 16 {
		t.Fatalf("expected one coherent 16px copy, got %v", moved)
	}
	out := a.Clone()
	for _, m := range moved {
		r := m.Destination
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), a.Row(m.Source.Y+y-r.Min.Y, m.Source.X, r.Dx()))
		}
	}
	for _, r := range repair {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !bytes.Equal(out.Pix, b.Pix) {
		t.Fatal("incorrect repair")
	}
}

func TestScrollRepairCarvesFixedScrollbar(t *testing.T) {
	a, b := scrollFixture(t, 1024, 768)
	// A changed overlay at the side of the moving document must not force
	// all rows underneath it through the pixel encoder.
	for y := 120; y < 400; y++ {
		for x := 1008; x < 1024; x++ {
			copy(b.Row(y, x, 1), []byte{11, 45, 79, 255})
		}
	}
	damage, copies, repair, ok := PlanCoarseScrollCoalesced(a, b, nil, 256)
	if !ok || len(damage) == 0 {
		t.Fatal("no coarse scroll")
	}
	var carved bool
	out := a.Clone()
	for _, m := range copies {
		r := m.Destination
		if r.Min.Y == 120 && r.Max.Y == 400 && r.Max.X == 1008 {
			carved = true
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), a.Row(m.Source.Y+y-r.Min.Y, m.Source.X, r.Dx()))
		}
	}
	for _, r := range repair {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !carved || !bytes.Equal(out.Pix, b.Pix) {
		t.Fatalf("carve=%t, copies=%v", carved, copies)
	}
}

func TestScrollHintIsNotProof(t *testing.T) {
	a, b := scrollFixture(t, 1024, 768)
	for _, hint := range []int{16, -16, 9999, 0} {
		_, copies, repairs, ok := PlanCoarseScrollWithHint(a, b, nil, 256, true, hint)
		if !ok {
			t.Fatal(hint, "failed exact fallback")
		}
		got := a.Clone()
		for _, c := range copies {
			for y := 0; y < c.Destination.Dy(); y++ {
				copy(got.Row(c.Destination.Min.Y+y, c.Destination.Min.X, c.Destination.Dx()), a.Row(c.Source.Y+y, c.Source.X, c.Destination.Dx()))
			}
		}
		for _, r := range repairs {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				copy(got.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
			}
		}
		if !bytes.Equal(got.Pix, b.Pix) {
			t.Fatal(hint, "hint accepted without proof")
		}
	}
}
