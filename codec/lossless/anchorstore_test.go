package lossless

import (
	"bytes"
	"image"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestCompactAnchorRowsExactIndependent(t *testing.T) {
	const w, h = 1024, 320
	src := &frame.Buffer{Width: w, Height: h, Stride: w*4 + 13, Pix: bytes.Repeat([]byte{199}, (w*4+13)*h)}
	rng := rand.New(rand.NewSource(17))
	for y := 0; y < h; y += 4 {
		row := src.Row(y, 0, w)
		rng.Read(row)
		for j := 1; j < 4; j++ {
			copy(src.Row(y+j, 0, w), row)
		}
	}
	ref := CompactAnchorRows(src)
	if ref == nil || AnchorStorageBytes(ref) > w*h*4/2 {
		t.Fatal("did not compact duplicate scanlines")
	}
	if ref.Validate(w*h) != nil || ref.Validate(w*h-1) == nil {
		t.Fatal("invalid compact storage limit")
	}
	if !frame.CanReadConcurrently(ref) {
		t.Fatal("compact immutable reference is not concurrent")
	}
	for y := 0; y < h; y++ {
		if !bytes.Equal(ref.Row(y, 0, w), src.Row(y, 0, w)) || !bytes.Equal(ref.Row(y, 17, 37), src.Row(y, 17, 37)) {
			t.Fatalf("compact row %d differs", y)
		}
	}
	seed := bytes.Clone(ref.Row(4, 0, w))
	clear(src.Row(4, 0, w))
	if !bytes.Equal(seed, ref.Row(4, 0, w)) {
		t.Fatal("retained seed aliases original storage")
	}
	if !bytes.Equal(seed, ref.Row(5, 0, w)) {
		t.Fatal("deduplicated source row was mutated")
	}
	rng.Read(src.Pix)
	if CompactAnchorRows(src) != nil {
		t.Fatal("incompressible seed allocated another retained reference")
	}
}

func TestCompactAnchorAcrossSparseAndSpanDecoder(t *testing.T) {
	seed, _ := frame.New(1024, 320, 0)
	rng := rand.New(rand.NewSource(92))
	for y := 0; y < seed.Height; y += 8 {
		row := seed.Row(y, 0, seed.Width)
		rng.Read(row)
		for j := 1; j < 8; j++ {
			copy(seed.Row(y+j, 0, seed.Width), row)
		}
	}
	ref := CompactAnchorRows(seed)
	if ref == nil {
		t.Fatal("expected compact seed")
	}
	r := image.Rect(64, 16, 288, 40)
	want := seed.Clone()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := want.Row(y, r.Min.X, r.Dx())
		row[0] ^= 1
	}
	sparse, _, err := EncodeSparse(ref, want, r)
	if err != nil || len(sparse) == 0 {
		t.Fatal("sparse anchor patch", err)
	}
	got := seed.Clone()
	if err = DecodeSparse(got, ref, r, sparse); err != nil || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatal("compact sparse reference", err)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(want.Row(y, r.Min.X, r.Dx()), seed.Row(y+32, r.Min.X+128, r.Dx()))
	}
	idx := NewAnchorSpanIndex(ref)
	packet, err := EncodeAnchorSpans(idx, ref, seed, want, r, r.Dx()*r.Dy()*4)
	if err != nil || len(packet) == 0 {
		t.Fatal("compact span index", err)
	}
	got = seed.Clone()
	if err = DecodeAnchorSpans(got, seed, ref, r, packet); err != nil || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatal("compact spans exact pixels", err)
	}
}
