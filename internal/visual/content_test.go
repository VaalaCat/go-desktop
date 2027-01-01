package visual

import (
	"image"
	"math/rand/v2"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestPartitionDisjointMixedAndHomogeneous(t *testing.T) {
	b, _ := frame.New(1025, 515, 0)
	r := image.Rect(3, 7, 1025, 515)
	rng := rand.New(rand.NewPCG(1, 2))
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		for x := 0; x < b.Width; x++ {
			row[x*4+3] = 255
			if x >= 515 {
				row[x*4], row[x*4+1], row[x*4+2] = byte(rng.Uint32()), byte(rng.Uint32()), byte(rng.Uint32())
			}
		}
	}
	regions := Partition(b, r, 256)
	area := 0
	var continuous, structured bool
	for i, a := range regions {
		if !a.Rect.In(r) || a.Rect.Empty() {
			t.Fatal(a)
		}
		for _, p := range regions[:i] {
			if p.Rect.Overlaps(a.Rect) {
				t.Fatalf("overlap %v %v", p, a)
			}
		}
		area += a.Rect.Dx() * a.Rect.Dy()
		if a.Content == Structured {
			structured = true
		} else if a.Content == Continuous {
			continuous = true
		}
	}
	if area != r.Dx()*r.Dy() || !structured || !continuous {
		t.Fatal(regions, area)
	}
	for y := range b.Height {
		row := b.Row(y, 0, b.Width)
		for i := 0; i < len(row); i += 4 {
			copy(row[i:], []byte{40, 50, 60, 255})
		}
	}
	got := Partition(b, r, 256)
	if len(got) != 1 || got[0].Rect != r || got[0].Content != Structured {
		t.Fatalf("homogeneous region unnecessarily split: %v", got)
	}
}
