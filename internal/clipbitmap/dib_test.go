package clipbitmap

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"testing"
)

func TestStrictDIBV5BudgetAndMalformed(t *testing.T) {
	var p bytes.Buffer
	if e := png.Encode(&p, image.NewNRGBA(image.Rect(0, 0, 16, 16))); e != nil {
		t.Fatal(e)
	}
	if _, e := PNGToDIBV5Limit(p.Bytes(), 124+16*16*4-1); e == nil {
		t.Fatal("oversized decoded DIB")
	}
	d, e := PNGToDIBV5Limit(p.Bytes(), 124+16*16*4)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = DIBV5ToPNGStrict(d, 8192); e != nil {
		t.Fatal(e)
	}
	for i, mut := range []func([]byte) []byte{
		func(b []byte) []byte { return append(b, 0) },
		func(b []byte) []byte { return b[:len(b)-1] },
		func(b []byte) []byte { binary.LittleEndian.PutUint32(b, 40); return b },
		func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:], 0x7fffffff); return b },
		func(b []byte) []byte { binary.LittleEndian.PutUint32(b[112:], 124); return b },
		func(b []byte) []byte { binary.LittleEndian.PutUint32(b[20:], 1); return b },
	} {
		if _, e = DIBV5ToPNGStrict(mut(bytes.Clone(d)), 8192); e == nil {
			t.Fatal("accepted malformed DIB", i)
		}
	}
}
