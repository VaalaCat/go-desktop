package rectplan

import (
	"encoding/binary"
	"image"
	"math/rand/v2"
	"testing"
)

func TestPartitionExactCoverage(t *testing.T) {
	const width, height = 321, 259
	rng := rand.New(rand.NewPCG(3, 5))
	pix := make([]byte, width*height*4)
	row := func(y, x, w, _ int) []byte {
		i := (y*width + x) * 4
		return pix[i : i+w*4]
	}
	for trial := 0; trial < 20; trial++ {
		for i := 0; i < len(pix); i += 4 {
			binary.LittleEndian.PutUint32(pix[i:], rng.Uint32())
		}
		// Nonaligned, differently colored large shapes.
		bg := image.Rect(7+trial%8, 5, 276, 233-trial%7)
		for y := bg.Min.Y; y < bg.Max.Y; y++ {
			for x := bg.Min.X; x < bg.Max.X; x++ {
				binary.LittleEndian.PutUint32(row(y, x, 1, 0), 0xff443322)
			}
		}
		hole := image.Rect(117, 93, 195, 160)
		for y := hole.Min.Y; y < hole.Max.Y; y++ {
			for x := hole.Min.X; x < hole.Max.X; x++ {
				binary.LittleEndian.PutUint32(row(y, x, 1, 0), rng.Uint32())
			}
		}
		r := image.Rect(5, 3, 304, 249)
		for _, cap := range []int{1, 4, 8, 16} {
			parts := Partition(row, r, 1024, 20, cap)
			if parts == nil {
				continue
			}
			if len(parts) > cap {
				t.Fatalf("budget: %d > %d", len(parts), cap)
			}
			coverage := make([]int, width*height)
			for _, p := range parts {
				if p.Bounds.Empty() || !p.Bounds.In(r) {
					t.Fatalf("bad partition %v for %v", p, r)
				}
				for y := p.Bounds.Min.Y; y < p.Bounds.Max.Y; y++ {
					for x := p.Bounds.Min.X; x < p.Bounds.Max.X; x++ {
						coverage[y*width+x]++
						if p.Solid && binary.LittleEndian.Uint32(row(y, x, 1, 0)) != p.Pixel {
							t.Fatalf("unproven solid at %d,%d in %v", x, y, p)
						}
					}
				}
			}
			for y := 0; y < height; y++ {
				for x := 0; x < width; x++ {
					want := 0
					if image.Pt(x, y).In(r) {
						want = 1
					}
					if coverage[y*width+x] != want {
						t.Fatalf("bad coverage at %d,%d", x, y)
					}
				}
			}
		}
		if parts := Partition(row, r, 1024, 20, 16); len(parts) < 2 {
			t.Fatalf("fixture should split: %v", parts)
		}
	}
}

func TestSolidScratchLanes(t *testing.T) {
	const width = 8
	var pix [width * 8 * 4]byte
	var scratch [2][width * 4]byte
	row := func(y, x, w, lane int) []byte {
		i := (y*width + x) * 4
		copy(scratch[lane][:], pix[i:i+w*4])
		return scratch[lane][:w*4]
	}
	if _, ok := Solid(row, image.Rect(0, 0, 8, 8)); !ok {
		t.Fatal("uniform")
	}
	pix[(4*width+3)*4] = 1
	if _, ok := Solid(row, image.Rect(0, 0, 8, 8)); ok {
		t.Fatal("unproven interior changed")
	}
}
