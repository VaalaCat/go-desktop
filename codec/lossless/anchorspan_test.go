package lossless

import (
	"bytes"
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestAnchorSpansMixedSourcesAndBounds(t *testing.T) {
	const w, h = 320, 180
	a, _ := frame.New(w, h, 0)
	p, _ := frame.New(w, h, 0)
	c, _ := frame.New(w, h, 0)
	rng := rand.New(rand.NewSource(1749))
	rng.Read(a.Pix)
	rng.Read(p.Pix)
	rng.Read(c.Pix)
	r := image.Rect(12, 80, 292, 93)
	// Two distinct anchor sources, exact previous span, a solid span
	// and novel pixels. No full rectangle can match a single source.
	for dy := 0; dy < r.Dy(); dy++ {
		y := r.Min.Y + dy
		copy(c.Row(y, 12, 72), a.Row(7+dy, 23, 72))
		copy(c.Row(y, 84, 64), a.Row(43+dy, 101, 64))
		copy(c.Row(y, 148, 64), p.Row(y, 148, 64))
		for x := 212; x < 270; x++ {
			copy(c.Row(y, x, 1), []byte{4, 7, 93, 255})
		}
	}
	index := NewAnchorSpanIndex(a)
	wire, e := EncodeAnchorSpans(index, a, p, c, r, r.Dx()*r.Dy()*4-8)
	if e != nil || len(wire) < 2 || len(wire) > r.Dx()*r.Dy()*2 {
		t.Fatal(len(wire), e)
	}
	ws := AcquireRectWorkspace()
	defer ReleaseRectWorkspace(ws)
	for i := 0; i < 3; i++ {
		q, e := ws.EncodeAnchorSpans(index, a, p, c, r, r.Dx()*r.Dy()*4-8)
		if e != nil || !bytes.Equal(q, wire) {
			t.Fatal("workspace changed packet", e)
		}
		if q, e = ws.EncodeAnchorSpans(index, a, p, c, r, 8); e != nil || q != nil {
			t.Fatal("workspace limit", e)
		}
	}
	d := p.Clone()
	if e = DecodeAnchorSpans(d, p, a, r, wire); e != nil {
		t.Fatal(e)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if !bytes.Equal(d.Row(y, r.Min.X, r.Dx()), c.Row(y, r.Min.X, r.Dx())) {
			t.Fatal("pixel mismatch", y)
		}
	}
	for _, bad := range [][]byte{{0, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255}, {0, 1, 255, 255, 255, 255, 15}, {0, 4, 1}, {2, 0}, wire[:len(wire)-1], append(bytes.Clone(wire), 99)} {
		if e = DecodeAnchorSpans(d, p, a, r, bad); e == nil {
			t.Fatal("accepted malformed span")
		}
	}
	if q, e := EncodeAnchorSpans(index, a, p, c, r, 8); e != nil || q != nil {
		t.Fatal("ignored packet bound")
	}
}
