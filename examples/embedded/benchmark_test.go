package embedded

import (
	"context"
	"image"
	"testing"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// All cases consume every RGB pixel of the same alternating 1920x1080
// synthetic images. The first two also return the same owned NRGBA image.
// Case 3 consumes an immutable BGRA row view instead, so the representation
// differs deliberately. Source production is a prebuilt immutable fixture,
// NOT an OS grab, child process startup, compression, GPU map or network.
var checksumSink uint64

func sumImage(i *image.NRGBA) uint64 {
	var s uint64
	for y := 0; y < i.Bounds().Dy(); y++ {
		row := i.Pix[y*i.Stride : y*i.Stride+i.Bounds().Dx()*4]
		for x := 0; x < len(row); x += 4 {
			s += uint64(row[x]) + uint64(row[x+1]) + uint64(row[x+2])
		}
	}
	return s
}
func sumPixels(i frame.PixelReader) uint64 {
	var s uint64
	bounds := i.Bounds()
	for y := 0; y < bounds.Dy(); y++ {
		row := i.Row(y, 0, bounds.Dx())
		for x := 0; x < len(row); x += 4 {
			s += uint64(row[x]) + uint64(row[x+1]) + uint64(row[x+2])
		}
	}
	return s
}
func BenchmarkPersistentEmbedding(b *testing.B) {
	ctx := context.Background()
	for _, mode := range []string{"one-shot-owned", "persistent-owned", "persistent-rows"} {
		b.Run(mode, func(b *testing.B) {
			p := fixture(b, 1920, 1080)
			var h *Host
			var err error
			if mode != "one-shot-owned" {
				h, err = Open(ctx, godesktop.WithProvider(p))
				if err != nil {
					b.Fatal(err)
				}
				defer h.Close()
			}
			want := []uint64{sumPixels(p.frames[0]), sumPixels(p.frames[1])}
			b.ReportAllocs()
			b.SetBytes(1920 * 1080 * 4)
			b.ResetTimer()
			var seq uint64
			for i := 0; i < b.N; i++ {
				var sum uint64
				if mode == "one-shot-owned" {
					im, e := godesktop.Screenshot(ctx, godesktop.WithProvider(p))
					if e != nil {
						b.Fatal(e)
					}
					sum = sumImage(im)
				} else {
					if i > 0 {
						if e := p.current.PublishOwned(p.frames[i%2]); e != nil {
							b.Fatal(e)
						}
					}
					if mode == "persistent-owned" {
						im, e := h.Screenshot(ctx)
						if e != nil {
							b.Fatal(e)
						}
						sum = sumImage(im)
					} else {
						f, e := h.NextPixels(ctx, seq)
						if e != nil {
							b.Fatal(e)
						}
						if f.Sequence <= seq {
							b.Fatal("stale sequence")
						}
						seq = f.Sequence
						sum = sumPixels(f.Pixels)
						f.Close()
					}
				}
				if sum != want[i%2] {
					b.Fatalf("fixture checksum mismatch: %d", sum)
				}
				checksumSink = sum
			}
			b.StopTimer()
			b.ReportMetric(float64(p.opened)/float64(b.N), "opens/op")
			b.ReportMetric(0, "wire-B/op")
		})
	}
}
