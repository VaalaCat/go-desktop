package lossless

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

func TestSharedPixelKernelsLongRows(t *testing.T) {
	rng := rand.New(rand.NewSource(33))
	for _, w := range []int{0, 1, 4, 5, 15, 16, 17, 31, 32, 33, 1920, 3841} {
		for _, off := range []int{0, 1, 3, 15, 63} {
			srcBuf, prevBuf := make([]byte, w*4+off+13), make([]byte, w*4+off+13)
			rng.Read(srcBuf)
			rng.Read(prevBuf)
			src, prev := srcBuf[off:off+w*4], prevBuf[off:off+w*4]
			srcBefore, prevBefore := bytes.Clone(srcBuf), bytes.Clone(prevBuf)
			for _, alg := range []struct {
				name           string
				ref, optimized func([]byte)
			}{
				{"rgb", func(dst []byte) { Pack24Portable(dst, src, true) }, func(dst []byte) { PackRGB24(dst, src) }},
				{"bgr", func(dst []byte) { Pack24Portable(dst, src, false) }, func(dst []byte) { PackBGR24(dst, src) }},
				{"gradient", func(dst []byte) { GradientRowPortable(dst, src, prev, 1) }, func(dst []byte) { GradientRGBRow(dst, src, prev) }},
			} {
				n := w * 3
				want, got := bytes.Repeat([]byte{0xe7}, n+off+13), bytes.Repeat([]byte{0xe7}, n+off+13)
				alg.ref(want[off : off+n : off+n])
				alg.optimized(got[off : off+n : off+n])
				if !bytes.Equal(want, got) || !bytes.Equal(srcBefore, srcBuf) || !bytes.Equal(prevBefore, prevBuf) {
					t.Fatalf("%s width=%d offset=%d modified input, padding, or output mismatch", alg.name, w, off)
				}
			}
		}
	}
}

// Use the exact same fixture and metric in purego and architecture-specific
// runs. Results from amd64 must not be attributed to the ARM64 kernel.
func BenchmarkPixelKernelsRows(b *testing.B) {
	for _, w := range []int{1920, 3840} {
		src, prev := make([]byte, w*4), make([]byte, w*4)
		rng := rand.New(rand.NewSource(33))
		rng.Read(src)
		rng.Read(prev)
		out := make([]byte, w*3)
		for _, alg := range []struct {
			name string
			f    func()
		}{
			{"RGB/portable", func() { Pack24Portable(out, src, true) }},
			{"RGB/native", func() { PackRGB24(out, src) }},
			{"BGR/portable", func() { Pack24Portable(out, src, false) }},
			{"BGR/native", func() { PackBGR24(out, src) }},
			{"Gradient/portable", func() { GradientRowPortable(out, src, prev, 1) }},
			{"Gradient/native", func() { GradientRGBRow(out, src, prev) }},
		} {
			b.Run(fmt.Sprintf("%d/%s", w, alg.name), func(b *testing.B) {
				b.SetBytes(int64(len(src)))
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					alg.f()
				}
			})
		}
	}
}
