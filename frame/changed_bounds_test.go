package frame

import (
	"image"
	"math/rand"
	"testing"
)

func TestChangedBoundsExactExtrema(t *testing.T) {
	rng := rand.New(rand.NewSource(18))
	for k := 0; k < 60; k++ {
		a, _ := New(113, 65, 0)
		rng.Read(a.Pix)
		b := a.Clone()
		var want image.Rectangle
		for j := 0; j < k; j++ {
			x, y := rng.Intn(a.Width), rng.Intn(a.Height)
			b.Row(y, x, 1)[0] ^= 1
		}
		for y := 0; y < a.Height; y++ {
			for x := 0; x < a.Width; x++ {
				if a.Row(y, x, 1)[0] != b.Row(y, x, 1)[0] {
					want = want.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		got, ok := ChangedBounds(a, b)
		if !ok || got != want {
			t.Fatal(k, got, want)
		}
	}
}
