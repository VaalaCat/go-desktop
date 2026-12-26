package rfb

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"fmt"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

// 30 exactly the same 640x360 deterministic paints as nativecompare's
// textured-motion fixture. Also exercise low-color UI, richer palette and
// high-entropy noise to avoid choosing a compression mode from one scene.
func compressionFrames(kind string, count int) []*frame.Buffer {
	const w, h = 640, 360
	out := make([]*frame.Buffer, count)
	rng := rand.New(rand.NewSource(42))
	for k := 0; k < count; k++ {
		src, _ := frame.New(w, h, 0)
		out[k] = src
		if kind == "noise" {
			rng.Read(src.Pix)
			for i := 3; i < len(src.Pix); i += 4 {
				src.Pix[i] = 255
			}
			continue
		}
		for y := 0; y < h; y++ {
			row := src.Row(y, 0, w)
			for x := 0; x < w; x++ {
				i := x * 4
				switch kind {
				case "texture":
					row[i], row[i+1], row[i+2] = byte((x+k*7)^y), byte(y*2+k*3), byte(x/2+y/3+k*11)
				case "ui16":
					c := byte(((x+k*9)/24 + (y+k*5)/16*3) % 16)
					row[i], row[i+1], row[i+2] = c*17, c*11, c*7
				case "palette128":
					c := byte(rng.Intn(128))
					row[i], row[i+1], row[i+2] = c, c*37, c*7
				case "photo":
					// Mixed non-uniform local gradients plus deterministic
					// low-amplitude texture; not real photographic content.
					v := (x*3 + y*5 + k*13) ^ ((x * y) >> 6)
					row[i], row[i+1], row[i+2] = byte(v), byte((v>>1)+y+k*7), byte((v>>3)^x)
				default:
					panic("unknown fixture")
				}
				row[i+3] = 255
			}
		}
	}
	return out
}

func BenchmarkTightGradientDeflateLevels(b *testing.B) {
	for _, kind := range []string{"texture", "photo", "noise"} {
		frames := compressionFrames(kind, 30)
		raw := make([][]byte, len(frames))
		for i, f := range frames {
			raw[i] = make([]byte, f.Width*f.Height*3)
			tightGradientBGRA(raw[i], f, f.Bounds())
		}
		for _, level := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9} {
			b.Run(fmt.Sprintf("%s/level%d", kind, level), func(b *testing.B) {
				var wire bytes.Buffer
				z, e := zlib.NewWriterLevel(&wire, level)
				if e != nil {
					b.Fatal(e)
				}
				b.ReportAllocs()
				b.SetBytes(int64(len(raw[0])))
				b.ResetTimer()
				var bytesWritten int64
				for i := 0; i < b.N; i++ {
					wire.Reset()
					if _, e := z.Write(raw[i%len(raw)]); e != nil {
						b.Fatal(e)
					}
					if e := z.Flush(); e != nil {
						b.Fatal(e)
					}
					bytesWritten += int64(wire.Len())
				}
				b.ReportMetric(float64(bytesWritten)/float64(b.N), "wire-B/op")
			})
		}
	}
}

func BenchmarkTightEncoderScenes(b *testing.B) {
	for _, kind := range []string{"texture", "photo", "ui16", "palette128", "noise"} {
		frames := compressionFrames(kind, 30)
		b.Run(kind, func(b *testing.B) {
			var e tightEncoder
			var wire bytes.Buffer
			w := bufio.NewWriterSize(&wire, 64*1024)
			b.ReportAllocs()
			b.SetBytes(int64(len(frames[0].Pix)))
			b.ResetTimer()
			var bytesWritten int64
			for i := 0; i < b.N; i++ {
				wire.Reset()
				f := frames[i%len(frames)]
				if err := e.encode(w, f, f.Bounds(), DefaultPixelFormat()); err != nil {
					b.Fatal(err)
				}
				if err := w.Flush(); err != nil {
					b.Fatal(err)
				}
				bytesWritten += int64(wire.Len())
			}
			b.ReportMetric(float64(bytesWritten)/float64(b.N), "wire-B/op")
		})
	}
}

func BenchmarkTightDenseLevels(b *testing.B) {
	frames := compressionFrames("texture", 30)
	for _, level := range []int{1, 6, 8, 9} {
		b.Run(fmt.Sprintf("level%d", level), func(b *testing.B) {
			var en tightEncoder
			en.denseLevel = level
			var wire bytes.Buffer
			w := bufio.NewWriterSize(&wire, 64*1024)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for i := 0; i < b.N; i++ {
				wire.Reset()
				f := frames[i%len(frames)]
				if err := en.encode(w, f, f.Bounds(), DefaultPixelFormat()); err != nil {
					b.Fatal(err)
				}
				if err := w.Flush(); err != nil {
					b.Fatal(err)
				}
				n += int64(wire.Len())
			}
			b.ReportMetric(float64(n)/float64(b.N), "wire-B/op")
		})
	}
}
func BenchmarkCodecPacking(b *testing.B) {
	src := make([]byte, 3840*4)
	rand.New(rand.NewSource(3)).Read(src)
	dst := make([]byte, 3840*3)
	for _, rgb := range []bool{false, true} {
		b.Run(fmt.Sprintf("rgb=%t/portable", rgb), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			for i := 0; i < b.N; i++ {
				pack24Portable(dst, src, rgb)
			}
		})
		b.Run(fmt.Sprintf("rgb=%t/native", rgb), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			for i := 0; i < b.N; i++ {
				if rgb {
					packRGB24(dst, src)
				} else {
					packBGR24(dst, src)
				}
			}
		})
	}
}
func BenchmarkCodecGradientRow(b *testing.B) {
	row, prev := make([]byte, 640*4), make([]byte, 640*4)
	rng := rand.New(rand.NewSource(9))
	rng.Read(row)
	rng.Read(prev)
	dst := make([]byte, 640*3)
	b.Run("portable", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(row)))
		for i := 0; i < b.N; i++ {
			gradientRowPortable(dst, row, prev, 1)
		}
	})
	b.Run("native", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(row)))
		for i := 0; i < b.N; i++ {
			gradientRGBRow(dst, row, prev)
		}
	})
}
