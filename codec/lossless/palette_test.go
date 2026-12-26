package lossless

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"image"
	"testing"
)

func TestPaletteRoundTrip(t *testing.T) {
	a, _ := frame.New(100, 99, 0)
	r := image.Rect(3, 4, 95, 90)
	for y := 0; y < a.Height; y++ {
		for x := 0; x < a.Width; x++ {
			p := a.Row(y, x, 1)
			v := byte((x + y) % 17)
			p[0], p[1], p[2], p[3] = v, v*2, 255-v, byte(v+1)
		}
	}
	p, e := EncodePalette(a, r)
	if e != nil || len(p) == 0 {
		t.Fatal(e)
	}
	b := a.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		clear(b.Row(y, r.Min.X, r.Dx()))
	}
	if e = DecodePalette(b, r, p); e != nil || !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal(e)
	}
	if DecodePalette(b, r, p[:len(p)-1]) == nil {
		t.Fatal("truncated palette accepted")
	}
	if DecodePalette(b, r, append(bytes.Clone(p), 0)) == nil {
		t.Fatal("trailing palette bytes accepted")
	}
}
