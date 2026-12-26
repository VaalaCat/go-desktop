package frame

import (
	"bytes"
	"image"
	"testing"
)

// splitRows models a generic immutable reader with some spans crossing
// noncontiguous storage. Its Row must allocate for stitched spans.
type splitRows struct {
	b     *Buffer
	split int
}

func (s *splitRows) Bounds() image.Rectangle      { return s.b.Bounds() }
func (s *splitRows) Validate(maxPixels int) error { return s.b.Validate(maxPixels) }
func (s *splitRows) Row(y, x, w int) []byte       { return s.RowWithScratch(y, x, w, nil) }
func (s *splitRows) RowWithScratch(y, x, w int, scratch []byte) []byte {
	if y%2 == 1 || x+w <= s.split || x >= s.split {
		return s.b.Row(y, x, w)
	}
	if len(scratch) < 4*w {
		scratch = make([]byte, 4*w)
	}
	scratch = scratch[:4*w]
	// A split row uses separate immutable spans; copy into caller scratch.
	n := s.split - x
	copy(scratch[:n*4], s.b.Row(y, x, n))
	copy(scratch[n*4:], s.b.Row(y, s.split, w-n))
	return scratch
}

func TestClonePixelsScratchExactIndependent(t *testing.T) {
	b, e := New(67, 11, 0)
	if e != nil {
		t.Fatal(e)
	}
	for i := range b.Pix {
		b.Pix[i] = byte(i * 19)
	}
	s := &splitRows{b: b, split: 23}
	got := ClonePixels(s)
	if !bytes.Equal(got.Pix, b.Pix) {
		t.Fatal("clone changed exact BGRA values")
	}
	got.Pix[0] ^= 255
	got.Row(1, 0, 1)[0] ^= 255
	if b.Pix[0] != 0 || b.Row(1, 0, 1)[0] != byte((67*4*19)%256) {
		t.Fatal("clone aliases source on split or contiguous row")
	}
	// Only descriptor and full output allocation; no temporary stitched rows.
	if allocs := testing.AllocsPerRun(100, func() { _ = ClonePixels(s) }); allocs > 2 {
		t.Fatalf("clone allocated per row: %.1f", allocs)
	}
}

// Old generic cloning path copied each allocated scratchless row.
func clonePixelsPrior(s PixelReader) *Buffer {
	z := s.Bounds().Size()
	b, _ := New(z.X, z.Y, z.X*z.Y)
	for y := 0; y < z.Y; y++ {
		copy(b.Row(y, 0, z.X), s.Row(y, 0, z.X))
	}
	return b
}

var cloneSink *Buffer

func BenchmarkClonePixelsSplit1080p(b *testing.B) {
	src, _ := New(1920, 1080, 0)
	for i := range src.Pix {
		src.Pix[i] = byte(i * 19)
	}
	s := &splitRows{b: src, split: 777}
	for _, c := range []struct {
		name  string
		clone func(PixelReader) *Buffer
	}{{"prior", clonePixelsPrior}, {"scratch", ClonePixels}} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(src.Pix)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cloneSink = c.clone(s)
			}
			b.StopTimer()
			if !bytes.Equal(cloneSink.Pix, src.Pix) {
				b.Fatal("mismatched cloned bytes")
			}
		})
	}
}
