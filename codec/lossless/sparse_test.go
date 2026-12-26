package lossless

import (
	"bytes"
	"compress/zlib"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"testing"
)

func TestSparseExactUnalignedAndMalformed(t *testing.T) {
	a, _ := frame.New(131, 73, 0)
	for i := range a.Pix {
		a.Pix[i] = byte(i * 37)
	}
	b := a.Clone()
	r := image.Rect(3, 5, 128, 71)
	for y := r.Min.Y; y < r.Max.Y; y += 3 {
		for x := r.Min.X; x < r.Max.X; x += 11 {
			b.Row(y, x, 1)[2] ^= 255
		}
	}
	p, n, e := EncodeSparse(a, b, r)
	if e != nil || n <= 0 || len(p) == 0 {
		t.Fatal(n, e)
	}
	d, _ := frame.New(131, 73, 0)
	copy(d.Pix, a.Pix)
	if err := DecodeSparse(d, a, r, p); err != nil || !bytes.Equal(d.Pix, b.Pix) {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{p[:len(p)-1], append(bytes.Clone(p), 1)} {
		if DecodeSparse(d, a, r, bad) == nil {
			t.Fatal("bad packet accepted")
		}
	}
	var buf bytes.Buffer
	z := zlib.NewWriter(&buf)
	z.Write(make([]byte, (r.Dx()*r.Dy()+7)/8))
	z.Close()
	if DecodeSparse(d, a, r, buf.Bytes()) == nil {
		t.Fatal("all-clear mask accepted")
	}
	if DecodeSparse(a, a, r, p) == nil {
		t.Fatal("mutable baseline accepted")
	}
}

// Large masks count changes before gathering literals; a failed density
// heuristic must not create a partial sparse update.
func TestSparseLargeMaskExactAndDenseMiss(t *testing.T) {
	const w, h = 800, 400
	a, _ := frame.New(w, h, 0)
	r := a.Bounds()
	b := a.Clone()
	for i := 0; i < w*h; i += 97 {
		b.Pix[i*4] = byte(i/97 + 1)
	}
	p, _, err := EncodeSparse(a, b, r)
	if err != nil || len(p) == 0 {
		t.Fatal("large sparse", len(p), err)
	}
	out := a.Clone()
	if err = DecodeSparse(out, a, r, p); err != nil || !bytes.Equal(out.Pix, b.Pix) {
		t.Fatal("large exact", err)
	}
	// Ensure the sample passes even though most actual pixels differ.
	c := a.Clone()
	for i := 0; i < w*h; i++ {
		c.Pix[i*4] = 1
	}
	step := max(1, w*h/128) | 1
	for i := 0; i < w*h; i += step {
		c.Pix[i*4] = 0
	}
	p, _, err = EncodeSparse(a, c, r)
	if err != nil || p != nil {
		t.Fatal("dense candidate should fail exactly", len(p), err)
	}
}
