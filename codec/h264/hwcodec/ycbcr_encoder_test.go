package hwcodec

import (
	"bytes"
	"image"
	"testing"
)

func TestPlanarNV12ExactCodeValues(t *testing.T) {
	size := image.Pt(4, 2)
	src := image.NewYCbCr(image.Rectangle{Max: size}, image.YCbCrSubsampleRatio420)
	copy(src.Y, []byte{0, 16, 235, 255, 1, 17, 236, 254})
	copy(src.Cb, []byte{0, 255})
	copy(src.Cr, []byte{255, 0})
	planes, strides, e := planarNV12(src, size, make([]byte, 4))
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(planes[0], src.Y) || !bytes.Equal(planes[1], []byte{0, 255, 255, 0}) || strides[0] != 4 || strides[1] != 4 {
		t.Fatal("range or plane change")
	}
	src.Cr = src.Cr[:1]
	if _, _, e = planarNV12(src, size, make([]byte, 4)); e == nil {
		t.Fatal("short chroma accepted")
	}
}
