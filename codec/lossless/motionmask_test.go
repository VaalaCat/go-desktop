package lossless

import (
	"bytes"
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestMotionMaskExactAndInvalid(t *testing.T) {
	for _, w := range []int{111, 112} {
		for _, opaque := range []bool{false, true} {
			old, _ := frame.New(160, 130, 0)
			rng := rand.New(rand.NewSource(42))
			_, _ = rng.Read(old.Pix)
			for i := 3; i < len(old.Pix); i += 4 {
				old.Pix[i] = 255
			}
			cur := old.Clone()
			r := image.Rect(17, 18, 17+w, 92)
			source := image.Pt(5, 8)
			for y := 0; y < r.Dy(); y++ {
				line := cur.Row(r.Min.Y+y, r.Min.X, w)
				copy(line, old.Row(source.Y+y, source.X, w))
				for x := 0; x < w; x++ {
					if (x+y)%3 == 0 {
						line[x*4] ^= byte(y + 1)
						if !opaque {
							line[x*4+3] = 19
						}
					}
				}
			}
			p, err := EncodeMotionMask(old, cur, r, source)
			if err != nil || len(p) == 0 || p[0] != map[bool]byte{false: 0, true: 1}[opaque] {
				t.Fatal(w, opaque, len(p), err)
			}
			out := old.Clone()
			if err = DecodeMotionMaskTo(out, old, r, source, p); err != nil || !bytes.Equal(out.Pix, cur.Pix) {
				t.Fatal(w, opaque, err)
			}
			for _, bad := range [][]byte{p[:len(p)-2], append(bytes.Clone(p), 1), append([]byte{2}, p[1:]...)} {
				out = old.Clone()
				if err = DecodeMotionMaskTo(out, old, r, source, bad); err == nil || !bytes.Equal(out.Pix, old.Pix) {
					t.Fatal("invalid stream mutated destination", err)
				}
			}
			if err = DecodeMotionMaskTo(out, old, r, image.Pt(-1, 0), p); err == nil {
				t.Fatal("out of bounds reference")
			}
		}
	}
}

func TestMotionMaskClippedReference(t *testing.T) {
	old, _ := frame.New(128, 100, 0)
	rng := rand.New(rand.NewSource(31))
	_, _ = rng.Read(old.Pix)
	for i := 3; i < len(old.Pix); i += 4 {
		old.Pix[i] = 255
	}
	cur := old.Clone()
	r := image.Rect(0, 0, 110, 90)
	source := image.Pt(-11, -7)
	for y := 0; y < 90; y++ {
		line := cur.Row(y, 0, 110)
		if y >= 7 {
			copy(line[11*4:], old.Row(y-7, 0, 99))
		}
		for x := 0; x < 110; x++ {
			if y < 7 || x < 11 || (x+y)%5 == 0 {
				line[x*4] ^= 31
			}
		}
	}
	p, err := EncodeMotionMask(old, cur, r, source)
	if err != nil || p == nil {
		t.Fatal("clipped reference", err)
	}
	out := old.Clone()
	if err = DecodeMotionMaskTo(out, old, r, source, p); err != nil || !bytes.Equal(out.Pix, cur.Pix) {
		t.Fatal("clipped exact", err)
	}
	out = old.Clone()
	if err = DecodeMotionMaskTo(out, old, r, image.Pt(-12, -8), p); err == nil || !bytes.Equal(out.Pix, old.Pix) {
		t.Fatal("out-of-bounds clear bit not rejected", err)
	}
}
