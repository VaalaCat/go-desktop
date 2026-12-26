package clipboard

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestDIBV5RoundTrip(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 1, G: 2, B: 3, A: 4})
	img.SetNRGBA(1, 1, color.NRGBA{R: 5, G: 6, B: 7, A: 255})
	var p bytes.Buffer
	if e := png.Encode(&p, img); e != nil {
		t.Fatal(e)
	}
	dib, e := PNGToDIBV5(p.Bytes())
	if e != nil {
		t.Fatal(e)
	}
	out, e := DIBToPNG(dib, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	got, e := png.Decode(bytes.NewReader(out))
	if e != nil {
		t.Fatal(e)
	}
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			if color.NRGBAModel.Convert(got.At(x, y)) != img.At(x, y) {
				t.Fatal(x, y, got.At(x, y), img.At(x, y))
			}
		}
	}
	if _, e = DIBToPNG(dib, 1); e == nil {
		t.Fatal("missing limit")
	}
	binary.LittleEndian.PutUint32(dib[8:], 0x80000000)
	if _, e = DIBToPNG(dib, 1<<20); e == nil {
		t.Fatal("malicious image accepted")
	}
}
func TestDIBBottomUp24Bit(t *testing.T) {
	d := make([]byte, 48)
	binary.LittleEndian.PutUint32(d[0:], 40)
	binary.LittleEndian.PutUint32(d[4:], 1)
	binary.LittleEndian.PutUint32(d[8:], 2)
	binary.LittleEndian.PutUint16(d[12:], 1)
	binary.LittleEndian.PutUint16(d[14:], 24)
	copy(d[40:], []byte{3, 2, 1, 0, 6, 5, 4, 0})
	p, e := DIBToPNG(d, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	img, e := png.Decode(bytes.NewReader(p))
	if e != nil {
		t.Fatal(e)
	}
	if color.NRGBAModel.Convert(img.At(0, 0)) != (color.NRGBA{R: 4, G: 5, B: 6, A: 255}) || color.NRGBAModel.Convert(img.At(0, 1)) != (color.NRGBA{R: 1, G: 2, B: 3, A: 255}) {
		t.Fatal("incorrect rows")
	}
}
