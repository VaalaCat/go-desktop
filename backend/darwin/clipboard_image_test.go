package darwin

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestTIFFClipboardRoundTrip(t *testing.T) {
	im := image.NewNRGBA(image.Rect(0, 0, 24, 18))
	im.SetNRGBA(5, 7, color.NRGBA{80, 180, 230, 255})
	im.SetNRGBA(6, 8, color.NRGBA{120, 80, 30, 128})
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		t.Fatal(e)
	}
	tiff, e := clipboardPNGToTIFF(b.Bytes(), 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	p, e := clipboardTIFFToPNG(tiff, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	got, e := png.Decode(bytes.NewReader(p))
	if e != nil {
		t.Fatal(e)
	}
	for y := 0; y < 18; y++ {
		for x := 0; x < 24; x++ {
			if color.NRGBAModel.Convert(got.At(x, y)) != color.NRGBAModel.Convert(im.At(x, y)) {
				t.Fatal(x, y, got.At(x, y), im.At(x, y))
			}
		}
	}
	if _, e = clipboardTIFFToPNG(tiff, 16); e == nil {
		t.Fatal("output budget bypass")
	}
	if _, e = clipboardTIFFToPNG([]byte("corrupt"), 1024); e == nil {
		t.Fatal("accepted malformed tiff")
	}
}
