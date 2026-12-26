package rfb

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestCodecPixelsUnalignedExactBounds(t *testing.T) {
	rng := rand.New(rand.NewSource(21))
	for off := 0; off < 16; off++ {
		for _, w := range []int{1, 2, 3, 4, 5, 7, 8, 13, 15, 16, 17, 31, 32, 33, 63, 64, 65, 127, 128, 129, 511, 640, 641} {
			srcbuf := make([]byte, off+w*4+16)
			prevbuf := make([]byte, off+w*4+16)
			rng.Read(srcbuf)
			rng.Read(prevbuf)
			src, prev := srcbuf[off:off+w*4], prevbuf[off:off+w*4]
			oldSrc, oldPrev := append([]byte(nil), srcbuf...), append([]byte(nil), prevbuf...)
			for _, rgb := range []bool{false, true} {
				want := make([]byte, off+w*3+19)
				rng.Read(want)
				got := append([]byte(nil), want...)
				pack24Portable(want[off:off+w*3], src, rgb)
				if rgb {
					packRGB24(got[off:off+w*3], src)
				} else {
					packBGR24(got[off:off+w*3], src)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("pack mismatch rgb %t off %d width %d", rgb, off, w)
				}
			}
			want := make([]byte, off+w*3+19)
			rng.Read(want)
			got := append([]byte(nil), want...)
			gradientRowPortable(want[off:off+w*3], src, prev, 1)
			gradientRGBRow(got[off:off+w*3], src, prev)
			if !bytes.Equal(got, want) {
				t.Fatalf("gradient mismatch off %d width %d", off, w)
			}
			if !bytes.Equal(srcbuf, oldSrc) || !bytes.Equal(prevbuf, oldPrev) {
				t.Fatal("codec mutated immutable input")
			}
		}
	}
}

func TestGradientCompressionBudget(t *testing.T) {
	if got := gradientMode(make([]byte, 8192)); got != tightDenseGradientStream {
		t.Fatal("dense gradient not selected")
	}
	if got := gradientMode(make([]byte, (1<<20)+1)); got != tightGradientStream {
		t.Fatal("large gradient CPU budget exceeded")
	}
	p := make([]byte, 8192)
	rand.New(rand.NewSource(5)).Read(p)
	if got := gradientMode(p); got != tightGradientStream {
		t.Fatal("unpredictable gradient selected expensive compression")
	}
}
