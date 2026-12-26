package framestore

import (
	"bytes"
	"context"
	"image"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestScratchRowAcrossPatch(t *testing.T) {
	b, _ := frame.New(128, 32, 0)
	for i := range b.Pix {
		b.Pix[i] = byte(i * 7)
	}
	r := rowsFromFlat(b)
	d := image.Rect(16, 0, 112, 16)
	pix := make([]byte, d.Dx()*d.Dy()*4)
	for i := range pix {
		pix[i] = byte(i * 13)
	}
	r = r.patch(pix, d.Dx()*4, d, []image.Rectangle{d}, true)
	scratch := make([]byte, 128*4)
	want := r.Row(2, 0, 128)
	got := r.RowWithScratch(2, 0, 128, scratch)
	if !bytes.Equal(got, want) || &got[0] != &scratch[0] {
		t.Fatal("cross-boundary span not correctly materialized into scratch")
	}
	if a := testing.AllocsPerRun(100, func() { _ = r.RowWithScratch(2, 0, 128, scratch) }); a != 0 {
		t.Fatal("scratch span allocated", a)
	}
}

func TestSharedRegionProofDoesNotHideOverlay(t *testing.T) {
	s := NewStore(4096)
	const w, h = 64, 64
	if e := s.PublishOwnedBGRA(make([]byte, w*h*4), w, h, time.Now()); e != nil {
		t.Fatal(e)
	}
	a, _, e := s.PixelSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	r := image.Rect(10, 10, 14, 14)
	pix := make([]byte, r.Dx()*r.Dy()*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i] = 255
	}
	if e = s.PublishOwnedPatch(pix, r, time.Now()); e != nil {
		t.Fatal(e)
	}
	b, _, e := s.PixelSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if frame.SharesRegion(a.Buffer, b.Buffer, r) {
		t.Fatal("overlapping changed patch falsely shared")
	}
	if !frame.SharesRegion(a.Buffer, b.Buffer, image.Rect(20, 10, 25, 15)) {
		t.Fatal("unchanged area in shared patch base not recognized")
	}
	if !frame.SharesRegion(a.Buffer, b.Buffer, image.Rect(0, 32, w, h)) {
		t.Fatal("shared bands not recognized")
	}
	diff := frame.DiffRects(a.Buffer, b.Buffer, nil, 32)
	if len(diff) != 1 || diff[0] != r {
		t.Fatal(diff)
	}
	for _, q := range diff {
		if !q.In(r) {
			t.Fatal(q)
		}
	}
}
