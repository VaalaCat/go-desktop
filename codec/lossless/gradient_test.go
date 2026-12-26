package lossless

import (
	"bytes"
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestGradientExactSubrectAndAlpha(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	src, _ := frame.New(91, 53, 0)
	rng.Read(src.Pix)
	for i := 3; i < len(src.Pix); i += 4 {
		src.Pix[i] = 255
	}
	for _, r := range []image.Rectangle{image.Rect(0, 0, 1, 1), image.Rect(1, 2, 2, 52), image.Rect(5, 7, 87, 8), image.Rect(3, 4, 90, 52), src.Bounds()} {
		if !Opaque(src, r) {
			t.Fatal("opaque rejected")
		}
		data := make([]byte, r.Dx()*r.Dy()*3)
		EncodeGradient(data, src, r)
		dst, _ := frame.New(src.Width, src.Height, 0)
		DecodeGradient(dst, r, data)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			if !bytes.Equal(src.Row(y, r.Min.X, r.Dx()), dst.Row(y, r.Min.X, r.Dx())) {
				t.Fatalf("roundtrip %v row%d", r, y)
			}
		}
	}
	src.Row(13, 17, 1)[3] = 254
	if Opaque(src, src.Bounds()) || Opaque(src, image.Rect(17, 13, 18, 14)) {
		t.Fatal("alpha discarded")
	}
	if !Opaque(src, image.Rect(0, 0, 17, 13)) {
		t.Fatal("outside alpha included")
	}
}
func TestSharedPackAndResidualUnaligned(t *testing.T) {
	rng := rand.New(rand.NewSource(19))
	for offset := 0; offset < 16; offset++ {
		for w := 1; w < 61; w++ {
			src, prev := make([]byte, w*4+offset), make([]byte, w*4+offset)
			rng.Read(src)
			rng.Read(prev)
			src = src[offset:]
			prev = prev[offset:]
			want, got := bytes.Repeat([]byte{0x55}, w*3+offset+9), bytes.Repeat([]byte{0x55}, w*3+offset+9)
			Pack24Portable(want[offset:offset+w*3], src, true)
			PackRGB24(got[offset:offset+w*3], src)
			if !bytes.Equal(want, got) {
				t.Fatal("RGB mismatch or overflow")
			}
			Pack24Portable(want[offset:offset+w*3], src, false)
			PackBGR24(got[offset:offset+w*3], src)
			if !bytes.Equal(want, got) {
				t.Fatal("BGR mismatch or overflow")
			}
			GradientRowPortable(want[offset:offset+w*3], src, prev, 1)
			GradientRGBRow(got[offset:offset+w*3], src, prev)
			if !bytes.Equal(want, got) {
				t.Fatal("gradient mismatch or overflow")
			}
		}
	}
}

// Reference P19 row decoder: maintain the original algorithm independently
// in tests, with actual per-channel clipping and previous-row boundaries.
func decodeGradientReference(row, prev, in []byte) {
	w := len(row) / 4
	if prev == nil {
		row[0], row[1], row[2], row[3] = in[2], in[1], in[0], 255
		for x := 1; x < w; x++ {
			i, j := x*4, x*3
			row[i], row[i+1], row[i+2], row[i+3] = in[j+2]+row[i-4], in[j+1]+row[i-3], in[j]+row[i-2], 255
		}
		return
	}
	row[0], row[1], row[2], row[3] = in[2]+prev[0], in[1]+prev[1], in[0]+prev[2], 255
	for x := 1; x < w; x++ {
		i, j := x*4, x*3
		row[i] = in[j+2] + ClampPredictor(row[i-4], prev[i], prev[i-4])
		row[i+1] = in[j+1] + ClampPredictor(row[i-3], prev[i+1], prev[i-3])
		row[i+2] = in[j] + ClampPredictor(row[i-2], prev[i+2], prev[i-2])
		row[i+3] = 255
	}
}

func TestGradientRowRegisterExactAgainstReference(t *testing.T) {
	rng := rand.New(rand.NewSource(654))
	for _, w := range []int{1, 2, 3, 16, 91, 256, 1920} {
		for n := 0; n < 20; n++ {
			in, prev := make([]byte, w*3), make([]byte, w*4)
			rng.Read(in)
			rng.Read(prev)
			if n%3 == 0 {
				prev = nil
			}
			old, new := make([]byte, w*4), make([]byte, w*4)
			decodeGradientReference(old, prev, in)
			DecodeGradientRow(new, prev, in)
			if !bytes.Equal(old, new) {
				t.Fatal("row mismatch", w, n)
			}
		}
	}
}

func BenchmarkDecodeGradientRowP20(b *testing.B) {
	const w = 1920
	rng := rand.New(rand.NewSource(654))
	in, prev := make([]byte, w*3), make([]byte, w*4)
	rng.Read(in)
	rng.Read(prev)
	dst := make([]byte, w*4)
	for _, test := range []struct {
		name   string
		decode func([]byte, []byte, []byte)
	}{
		{"reference", decodeGradientReference}, {"register", DecodeGradientRow},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				test.decode(dst, prev, in)
			}
		})
	}
}
