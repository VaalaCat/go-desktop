package lossless

import (
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestFindAnchorCopyArbitraryCoordinates(t *testing.T) {
	a, _ := frame.New(320, 240, 0)
	c, _ := frame.New(320, 240, 0)
	r := rand.New(rand.NewSource(1749))
	r.Read(a.Pix)
	r.Read(c.Pix)
	dst := image.Rect(100, 130, 196, 170)
	src := image.Pt(19, 31)
	for y := 0; y < dst.Dy(); y++ {
		copy(c.Row(dst.Min.Y+y, dst.Min.X, dst.Dx()), a.Row(src.Y+y, src.X, dst.Dx()))
	}
	if p, ok := FindAnchorCopy(a, c, dst); !ok || p != src {
		t.Fatal(p, ok)
	}
	c.Row(dst.Max.Y-1, dst.Min.X, 1)[2] ^= 1
	if _, ok := FindAnchorCopy(a, c, dst); ok {
		t.Fatal("accepted partial match")
	}
}
