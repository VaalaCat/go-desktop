package lossless

import (
	"bytes"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestSparseInPlaceTransactional(t *testing.T) {
	base, _ := frame.New(128, 128, 0)
	cur := base.Clone()
	r := image.Rect(4, 4, 124, 124)
	for i := 0; i < 20; i++ {
		cur.Row(8+i, 9+i, 1)[0] = 255
	}
	for _, c := range []struct {
		encode func(frame.PixelReader, frame.PixelReader, image.Rectangle) ([]byte, int, error)
		apply  func(*frame.Buffer, image.Rectangle, []byte) error
	}{{EncodeSparse, ApplySparseInPlace}, {EncodeSparseRuns, ApplySparseRunsInPlace}} {
		p, _, e := c.encode(base, cur, r)
		if e != nil || len(p) == 0 {
			t.Fatal("missing sparse fixture", e)
		}
		dst := base.Clone()
		bad := bytes.Clone(p)
		bad[len(bad)-1] ^= 1
		if e = c.apply(dst, r, bad); e == nil || !bytes.Equal(dst.Pix, base.Pix) {
			t.Fatal("failed transaction", e)
		}
		if e = c.apply(dst, r, p); e != nil || !bytes.Equal(dst.Pix, cur.Pix) {
			t.Fatal("exact in-place patch", e)
		}
	}
}
