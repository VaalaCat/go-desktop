package lossless

import (
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestOpaqueNativeEveryAlphaAndStride(t *testing.T) {
	b := &frame.Buffer{Width: 109, Height: 13, Stride: 109*4 + 13, Pix: make([]byte, (109*4+13)*13)}
	rng := rand.New(rand.NewSource(1749))
	rng.Read(b.Pix)
	for _, width := range []int{32, 33, 47, 63, 64, 96} {
		r := image.Rect(3, 2, 3+width, 11)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := b.Row(y, r.Min.X, r.Dx())
			for i := 3; i < len(row); i += 4 {
				row[i] = 255
			}
		}
		if !Opaque(b, r) {
			t.Fatalf("opaque rows rejected, width %d", width)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := b.Row(y, r.Min.X, r.Dx())
			for i := 3; i < len(row); i += 4 {
				row[i] = 254
				if Opaque(b, r) {
					t.Fatalf("alpha missed at width %d row %d byte %d", width, y, i)
				}
				row[i] = 255
			}
		}
	}
}

type opaquePortableRows struct{ frame.PixelReader }

func BenchmarkOpaqueRows(b *testing.B) {
	p, _ := frame.New(1920, 1080, 0)
	for i := 3; i < len(p.Pix); i += 4 {
		p.Pix[i] = 255
	}
	r := image.Rect(12, 8, 1308, 728)
	for _, mode := range []struct {
		name string
		read frame.PixelReader
	}{{"portable", opaquePortableRows{p}}, {"native", p}} {
		b.Run(mode.name, func(b *testing.B) {
			b.SetBytes(int64(r.Dx() * r.Dy() * 4))
			for i := 0; i < b.N; i++ {
				if !Opaque(mode.read, r) {
					b.Fatal("nonopaque")
				}
			}
		})
	}
}
