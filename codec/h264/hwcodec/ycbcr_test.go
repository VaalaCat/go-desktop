package hwcodec

import (
	"bytes"
	"context"
	"image"
	"testing"
	"time"

	hw "github.com/shibukawa/hwmediacodec"
	"github.com/shibukawa/hwmediacodec/mediaformat/annexb"
)

func TestNV12ToPlanarWithoutRangeConversion(t *testing.T) {
	f := &hw.Frame{Width: 3, Height: 3, Format: hw.NV12, Strides: []int{4, 6}, Planes: [][]byte{
		{0, 16, 235, 99, 255, 19, 32, 99, 0, 128, 254},
		{0, 255, 16, 240, 99, 99, 128, 127, 33, 222},
	}}
	p, e := copyYCbCr(nil, f)
	if e != nil {
		t.Fatal(e)
	}
	if p.Rect != image.Rect(0, 0, 3, 3) || !bytes.Equal(p.Y, []byte{0, 16, 235, 255, 19, 32, 0, 128, 254}) || !bytes.Equal(p.Cb, []byte{0, 16, 128, 33}) || !bytes.Equal(p.Cr, []byte{255, 240, 127, 222}) {
		t.Fatalf("range/sample changed: %+v", p)
	}
	p2, e := copyYCbCr(p, f)
	if e != nil || p2 != p {
		t.Fatal("owned plane reuse failed")
	}
	f.Strides[1] = 1 << 30
	if _, e = copyYCbCr(nil, f); e == nil {
		t.Fatal("out-of-range stride accepted")
	}
}
func TestHardwareYCbCrDecode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d, e := YCbCrDecoderFactory(ctx)
	if e != nil {
		t.Skipf("H264 hardware unavailable: %v", e)
	}
	defer d.Close()
	r := annexb.NewReader(bytes.NewReader(surfaceFixture), "h264")
	var first []byte
	for i := 0; i < 2; i++ {
		a, e := r.Next()
		if e != nil {
			t.Fatal(e)
		}
		p, e := d.Decode(ctx, a)
		if e != nil || p == nil {
			t.Fatalf("decode frame %d: %v", i, e)
		}
		if p.Rect != image.Rect(0, 0, 320, 180) {
			t.Fatal(p.Rect)
		}
		if i == 0 {
			first = bytes.Clone(p.Y)
		} else if bytes.Equal(first, p.Y) {
			t.Fatal("identical decoded pictures")
		}
	}
	t.Log("hardware NV12 decode and planar split passed; no AVC444 sample-range guarantee")
}
