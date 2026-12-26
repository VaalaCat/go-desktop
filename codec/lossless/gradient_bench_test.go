package lossless

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
)

// Independent per-rectangle streams (unlike Tight's persistent dictionary)
// with the exact deterministic 640x360 nativecompare texture expression.
func BenchmarkIndependentTextureGradient(b *testing.B) {
	const w, h = 640, 360
	frames := make([]*frame.Buffer, 30)
	for k := range frames {
		f, _ := frame.New(w, h, 0)
		for y := 0; y < h; y++ {
			row := f.Row(y, 0, w)
			for x := 0; x < w; x++ {
				i := x * 4
				row[i], row[i+1], row[i+2], row[i+3] = byte((x+k*7)^y), byte(y*2+k*3), byte(x/2+y/3+k*11), 255
			}
		}
		frames[k] = f
	}
	for _, mode := range []int{0, 1, 4, 6, 8, 9} {
		b.Run(fmt.Sprintf("mode%d", mode), func(b *testing.B) {
			var wire bytes.Buffer
			level := mode
			if level == 0 {
				level = 1
			}
			z, _ := zlib.NewWriterLevel(&wire, level)
			residual := make([]byte, w*h*3)
			var total int64
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				f := frames[i%len(frames)]
				wire.Reset()
				z.Reset(&wire)
				if mode == 0 {
					z.Write(f.Pix)
				} else {
					if !Opaque(f, f.Bounds()) {
						b.Fatal("fixture not opaque")
					}
					EncodeGradient(residual, f, f.Bounds())
					z.Write(residual)
				}
				z.Close()
				total += int64(wire.Len())
			}
			b.ReportMetric(float64(total)/float64(b.N), "wire-B/op")
		})
	}
}
