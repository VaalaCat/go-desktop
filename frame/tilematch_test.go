package frame

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

func TestFlatTileIdentityExactWithStride(t *testing.T) {
	const w, h = 81, 47
	p := &Buffer{Width: w, Height: h, Stride: w*4 + 16, Pix: make([]byte, (w*4+16)*h)}
	_, _ = rand.New(rand.NewSource(19)).Read(p.Pix)
	c := &Buffer{Width: w, Height: h, Stride: w*4 + 28, Pix: make([]byte, (w*4+28)*h)}
	for _, size := range []image.Point{{X: 1, Y: 1}, {X: 7, Y: 2}, {X: 31, Y: 3}, {X: 32, Y: 32}} {
		r := image.Rectangle{Min: image.Pt(12, 6), Max: image.Pt(12, 6).Add(size)}
		off := image.Pt(-5, 2)
		for y := 0; y < r.Dy(); y++ {
			copy(c.Row(r.Min.Y+y, r.Min.X, r.Dx()), p.Row(r.Min.Y+y+off.Y, r.Min.X+off.X, r.Dx()))
		}
		m := newTranslationTileMatcher(p, c, 32)
		if !m.equal(r, off) {
			t.Fatal("translated row mismatch", size)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := c.Row(y, r.Min.X, r.Dx())
			row[len(row)-1] ^= 1
			if m.equal(r, off) {
				t.Fatal("changed row missed", size, y)
			}
			row[len(row)-1] ^= 1
		}
	}
}

func TestPlanTranslationFromVerifiedOrStale(t *testing.T) {
	const w, h = 400, 300
	a, _ := New(w, h, 0)
	rng := rand.New(rand.NewSource(83))
	_, _ = rng.Read(a.Pix)
	b := a.Clone()
	region := image.Rect(0, 0, w, h)
	off := image.Pt(7, 3)
	target := region.Intersect(region.Sub(off))
	for y := target.Min.Y; y < target.Max.Y; y++ {
		copy(b.Row(y, target.Min.X, target.Dx()), a.Row(y+off.Y, target.Min.X+off.X, target.Dx()))
	}
	_, copies, repairs, ok := PlanTranslationFrom(a, b, region, off, 256)
	if !ok {
		t.Fatal("verified motion discarded")
	}
	out := a.Clone()
	for _, c := range copies {
		for y := 0; y < c.Destination.Dy(); y++ {
			copy(out.Row(c.Destination.Min.Y+y, c.Destination.Min.X, c.Destination.Dx()), a.Row(c.Source.Y+y, c.Source.X, c.Destination.Dx()))
		}
	}
	for _, r := range repairs {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(out.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx()))
		}
	}
	if !bytes.Equal(out.Pix, b.Pix) {
		t.Fatal("motion plan missed pixels")
	}
	if _, _, _, ok = PlanTranslationFrom(a, b, region, image.Pt(-21, 30), 256); ok {
		t.Fatal("stale vector accepted")
	}
	if _, _, _, ok = PlanTranslationFrom(a, b, region, image.Pt(int(^uint(0)>>1), 5), 256); ok {
		t.Fatal("extreme vector accepted")
	}
}

func TestFlatTileNativeEveryByte(t *testing.T) {
	const strideA, strideB, height = 173, 157, 19
	a := make([]byte, strideA*(height-1)+128)
	b := make([]byte, strideB*(height-1)+128)
	rng := rand.New(rand.NewSource(923))
	rng.Read(a)
	rng.Read(b)
	for y := 0; y < height; y++ {
		copy(b[y*strideB:y*strideB+128], a[y*strideA:y*strideA+128])
	}
	if eq, used := flatTileNative(a, b, strideA, strideB, 128, height); !used {
		t.Skip("native tile proof unavailable")
	} else if !eq {
		t.Fatal("equal native tile rejected")
	}
	for y := 0; y < height; y++ {
		for x := 0; x < 128; x++ {
			b[y*strideB+x] ^= 1
			eq, used := flatTileNative(a, b, strideA, strideB, 128, height)
			if !used || eq {
				t.Fatalf("native tile proof missed byte %d,%d", x, y)
			}
			b[y*strideB+x] ^= 1
		}
	}
}
