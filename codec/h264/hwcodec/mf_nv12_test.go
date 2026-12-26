package hwcodec

import "testing"

func TestNV12ExplicitReadback(t *testing.T) {
	// BT709 limited range neutral black, white, and padded pitch.
	y := []byte{16, 235, 7, 7, 16, 235, 7, 7}
	uv := []byte{128, 128, 9, 9}
	b, e := nv12BGRA(y, uv, 4, 2, 2, false, false)
	if e != nil {
		t.Fatal(e)
	}
	if b.Pix[0] != 0 || b.Pix[4] != 255 || b.Pix[3] != 255 || b.Pix[7] != 255 {
		t.Fatal(b.Pix)
	}
	if _, e = nv12BGRA(y[:2], uv, 4, 2, 2, false, false); e == nil {
		t.Fatal("accepted short luma")
	}
	if _, e = nv12BGRA(y, uv[:1], 4, 2, 2, false, false); e == nil {
		t.Fatal("accepted short chroma")
	}
}
