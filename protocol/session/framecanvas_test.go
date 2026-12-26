package session

import (
	"bytes"
	"image"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestPreserveUnchangedOverlapAndStride(t *testing.T) {
	for _, stride := range []int{128 * 4, 128*4 + 16} {
		b := &frame.Buffer{Width: 128, Height: 96, Stride: stride, Pix: make([]byte, 96*stride)}
		for i := range b.Pix {
			b.Pix[i] = byte(i*19 + i/7)
		}
		rs := []frameRect{{r: image.Rect(10, 0, 110, 65)}, {r: image.Rect(40, 50, 128, 96)}, {r: image.Rect(0, 12, 8, 46)}}
		var area int64
		for _, r := range rs {
			area += int64(r.r.Dx() * r.r.Dy())
		}
		out, err := preserveUnchanged(b, rs, area, 0)
		if err != nil {
			t.Fatal(err)
		}
		for y := 0; y < b.Height; y++ {
			for x := 0; x < b.Width; x++ {
				p := image.Pt(x, y)
				covered := false
				for _, r := range rs {
					covered = covered || p.In(r.r)
				}
				if !covered && !bytes.Equal(out.Row(y, x, 1), b.Row(y, x, 1)) {
					t.Fatalf("unchanged pixel lost at %v", p)
				}
				if covered && !bytes.Equal(out.Row(y, x, 1), []byte{0, 0, 0, 0}) {
					t.Fatalf("covered pixel unnecessarily copied at %v", p)
				}
			}
		}
		// Candidate mutation cannot touch published baseline.
		out.Row(95, 0, 1)[0] ^= 255
		if bytes.Equal(out.Row(95, 0, 1), b.Row(95, 0, 1)) {
			t.Fatal("aliased baseline")
		}
	}
}
func BenchmarkPreserve4KScroll(b *testing.B) {
	old, _ := frame.New(3840, 2160, 0)
	for i := range old.Pix {
		old.Pix[i] = byte(i)
	}
	rs := []frameRect{{r: image.Rect(24, 24, 3816, 2108)}, {r: image.Rect(24, 2108, 3816, 2136)}}
	var area int64
	for _, r := range rs {
		area += int64(r.r.Dx() * r.r.Dy())
	}
	b.Run("clone", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = old.Clone()
		}
	})
	b.Run("complement", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := preserveUnchanged(old, rs, area, 0)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestBorrowedSpareSkipsOverwrittenPixels(t *testing.T) {
	old, _ := frame.New(256, 256, 0)
	spare := old.Clone()
	for i := range old.Pix {
		old.Pix[i] = byte(i*31 + 1)
	}
	dirty := []image.Rectangle{image.Rect(20, 20, 200, 200)}
	for y := 0; y < old.Height; y++ {
		for x := 0; x < old.Width; x++ {
			if !image.Pt(x, y).In(dirty[0]) {
				copy(spare.Row(y, x, 1), old.Row(y, x, 1))
			}
		}
	}
	incoming := []frameRect{{r: image.Rect(40, 40, 160, 170)}, {r: image.Rect(155, 150, 220, 230)}}
	syncBorrowedSpare(spare, old, dirty, incoming)
	for y := 0; y < old.Height; y++ {
		for x := 0; x < old.Width; x++ {
			p := image.Pt(x, y)
			overwrite := p.In(incoming[0].r) || p.In(incoming[1].r)
			if !overwrite && !bytes.Equal(spare.Row(y, x, 1), old.Row(y, x, 1)) {
				t.Fatal("required preservation missed", p)
			}
			if overwrite && p.In(dirty[0]) && !bytes.Equal(spare.Row(y, x, 1), []byte{0, 0, 0, 0}) {
				t.Fatal("unnecessary copy into overwritten area", p)
			}
		}
	}
}
