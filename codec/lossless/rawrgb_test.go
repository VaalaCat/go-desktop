package lossless

import (
	"bytes"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestExpandBGR24BoundedRows(t *testing.T) {
	rng := rand.New(rand.NewSource(15))
	for w := 0; w < 100; w++ {
		for off := 0; off < 5; off++ {
			src := make([]byte, w*3+off)
			_, _ = rng.Read(src)
			ref := make([]byte, w*4)
			ExpandBGR24Portable(ref, src[off:])
			buf := bytes.Repeat([]byte{0x99}, w*4+off+5)
			ExpandBGR24(buf[off:off+w*4], src[off:])
			if !bytes.Equal(ref, buf[off:off+w*4]) || !bytes.Equal(buf[:off], bytes.Repeat([]byte{0x99}, off)) || !bytes.Equal(buf[off+w*4:], bytes.Repeat([]byte{0x99}, 5)) {
				t.Fatal(w, off, "pixel/tail")
			}
		}
	}
}
func TestRandomLikeRGBExactOpacityGuard(t *testing.T) {
	b, _ := frame.New(257, 129, 0)
	rng := rand.New(rand.NewSource(7))
	_, _ = rng.Read(b.Pix)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	if !PackedBGRLikely(b, nil, b.Bounds()) {
		t.Fatal("independent noisy pixels")
	}
	w := new(RectWorkspace)
	defer w.Close()
	o := RectOptions{PackedBGR: true, Gradient: true, Palette: true}
	res, e := w.Encode(b, nil, b.Bounds(), o, nil)
	if e != nil || res.Mode != RectBGR24 || res.Bytes != b.Width*b.Height*3 {
		t.Fatal(res, e)
	}
	b.Row(3, 4, 1)[3] = 7
	res, e = w.Encode(b, nil, b.Bounds(), o, nil)
	if e != nil || res.Mode == RectBGR24 {
		t.Fatal("alpha was discarded", res, e)
	}
}
