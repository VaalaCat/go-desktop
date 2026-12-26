package rfb

import (
	"bytes"
	"compress/flate"
	"fmt"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"testing"
)

func BenchmarkZRLETextureLevels(b *testing.B) {
	for _, level := range []int{1, 2, 3, 4, 5, 6, 7} {
		b.Run(string(rune('0'+level)), func(b *testing.B) {
			var raw bytes.Buffer
			frames := make([][]byte, 4)
			var e zrleEncoder
			for i := 0; i < len(frames); i++ {
				raw.Reset()
				src, _ := frame.New(640, 360, 0)
				for y := 0; y < src.Height; y++ {
					for x := 0; x < src.Width; x++ {
						j := (y*src.Width + x) * 4
						src.Pix[j], src.Pix[j+1], src.Pix[j+2], src.Pix[j+3] = byte((x+i*7)^y), byte(y*2+i*3), byte(x/2+y/3+i*11), 255
					}
				}
				for y := 0; y < src.Height; y += 64 {
					for x := 0; x < src.Width; x += 64 {
						raw.Write(e.encodeTile(src, image.Rect(x, y, min(x+64, src.Width), min(y+64, src.Height)), DefaultPixelFormat()))
					}
				}
				frames[i] = append([]byte(nil), raw.Bytes()...)
			}
			var out bytes.Buffer
			z, _ := flate.NewWriter(&out, level)
			b.ReportAllocs()
			b.ResetTimer()
			var total int64
			for i := 0; i < b.N; i++ {
				out.Reset()
				z.Write(frames[i%len(frames)])
				z.Flush()
				total += int64(out.Len())
			}
			b.ReportMetric(float64(total)/float64(b.N), "wire-B/op")
		})
	}
}

func BenchmarkZRLETextureHuffmanTiles(b *testing.B) {
	src, _ := frame.New(640, 360, 0)
	for y := 0; y < src.Height; y++ {
		for x := 0; x < src.Width; x++ {
			j := (y*src.Width + x) * 4
			src.Pix[j], src.Pix[j+1], src.Pix[j+2], src.Pix[j+3] = byte(x^y), byte(y*2), byte(x/2+y/3), 255
		}
	}
	var enc zrleEncoder
	var tiles [][]byte
	for y := 0; y < src.Height; y += 64 {
		for x := 0; x < src.Width; x += 64 {
			tiles = append(tiles, append([]byte(nil), enc.encodeTile(src, image.Rect(x, y, min(x+64, src.Width), min(y+64, src.Height)), DefaultPixelFormat())...))
		}
	}
	for _, group := range []int{1, 2, 4, 8, 60} {
		b.Run(fmt.Sprintf("group-%d", group), func(b *testing.B) {
			var out bytes.Buffer
			z, _ := flate.NewWriter(&out, flate.HuffmanOnly)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for i := 0; i < b.N; i++ {
				out.Reset()
				for j, tile := range tiles {
					z.Write(tile)
					if (j+1)%group == 0 {
						z.Flush()
					}
				}
				z.Flush()
				n += int64(out.Len())
			}
			b.ReportMetric(float64(n)/float64(b.N), "wire-B/op")
		})
	}
}

// Compare levels on identical already-filtered desktop tiles; no capture,
// pixel conversion, framing or network time in this diagnostic.
func BenchmarkZRLEFilteredUI(b *testing.B) {
	for _, kind := range []string{"ui16", "texture", "noise"} {
		fs := compressionFrames(kind, 6)
		var raw bytes.Buffer
		var enc zrleEncoder
		payloads := make([][]byte, len(fs))
		for i, f := range fs {
			raw.Reset()
			for y := 0; y < f.Height; y += 64 {
				for x := 0; x < f.Width; x += 64 {
					raw.Write(enc.encodeTile(f, image.Rect(x, y, min(x+64, f.Width), min(y+64, f.Height)), DefaultPixelFormat()))
				}
			}
			payloads[i] = append([]byte(nil), raw.Bytes()...)
		}
		for _, level := range []int{1, 2, 3, 4, 7} {
			b.Run(fmt.Sprintf("%s/level%d", kind, level), func(b *testing.B) {
				var output bytes.Buffer
				writer, e := flate.NewWriter(&output, level)
				if e != nil {
					b.Fatal(e)
				}
				n := int64(0)
				i := 0
				for b.Loop() {
					output.Reset()
					writer.Write(payloads[i%len(payloads)])
					writer.Flush()
					i++
					n += int64(output.Len())
				}
				b.ReportMetric(float64(n)/float64(b.N), "wire-B/op")
			})
		}
	}
}
