package frame

import (
	"bytes"
	"errors"
	"image"
	"io"
	"testing"
)

func TestCopyDeltaConservative(t *testing.T) {
	b, _ := New(64, 48, 0)
	for i := range b.Pix {
		b.Pix[i] = byte(i * 17)
	}
	r0 := image.Rect(2, 3, 6, 8)
	r1 := image.Rect(9, 17, 11, 21)
	f := PixelFrame{Buffer: b, Sequence: 3, DamageBase: 2, Damage: []image.Rectangle{r1}}
	f.DamageTrail = ExtendDamageTrail(nil, 1, 2, []image.Rectangle{r0})
	f.DamageTrail = ExtendDamageTrail(f.DamageTrail, 2, 3, f.Damage)
	dst := bytes.Repeat([]byte{0xaa}, 16)
	if d, err := f.CopyDelta(1, dst); !errors.Is(err, io.ErrShortBuffer) || d.Full || d.Base != 1 || d.Bytes != (r0.Dx()*r0.Dy()+r1.Dx()*r1.Dy())*4 || !bytes.Equal(dst, bytes.Repeat([]byte{0xaa}, 16)) {
		t.Fatalf("short copy altered buffer or lost plan: %+v %v", d, err)
	}
	dst = make([]byte, len(b.Pix))
	for _, after := range []uint64{0, 1, 2, 3, 4} {
		d, err := f.CopyDelta(after, dst)
		if err != nil || d.Sequence != 3 || d.Full != (after != 1 && after != 2) {
			t.Fatalf("after %d: %+v %v", after, d, err)
		}
		i := 0
		for _, r := range d.Rectangles {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				n := r.Dx() * 4
				if !bytes.Equal(dst[i:i+n], b.Row(y, r.Min.X, r.Dx())) {
					t.Fatal("wrong packed bytes")
				}
				i += n
			}
		}
		if i != d.Bytes {
			t.Fatal("incorrect byte count")
		}
	}
	f.Damage = []image.Rectangle{image.Rect(-1, 0, 2, 2)}
	if d, e := f.CopyDelta(2, dst); e != nil || !d.Full {
		t.Fatal("invalid damage did not fall back")
	}
	f.Damage = []image.Rectangle{b.Bounds(), r0}
	if d, e := f.CopyDelta(2, dst); e != nil || !d.Full {
		t.Fatal("dense damage did not fall back")
	}
	f.Damage = []image.Rectangle{}
	if d, e := f.CopyDelta(2, nil); e != nil || d.Full || d.Bytes != 0 {
		t.Fatal("known empty damage did not stay empty")
	}
}

func BenchmarkCopyPixelDelta(b *testing.B) {
	buf, _ := New(1920, 1080, 0)
	f := PixelFrame{Buffer: buf, Sequence: 2, DamageBase: 1, Damage: []image.Rectangle{image.Rect(100, 100, 200, 200)}}
	dst := make([]byte, len(buf.Pix))
	for _, tc := range []struct {
		name  string
		after uint64
		bytes int
	}{{"full", 0, len(dst)}, {"tile100x100", 1, 40000}} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(tc.bytes))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if d, e := f.CopyDelta(tc.after, dst); e != nil || d.Bytes != tc.bytes {
					b.Fatal(d, e)
				}
			}
		})
	}
}

func TestCompactDeltaRectsJoinsTilesWithoutHoles(t *testing.T) {
	bounds := image.Rect(0, 0, 100, 100)
	hints := []image.Rectangle{
		image.Rect(10, 10, 15, 15), image.Rect(15, 15, 20, 20),
		image.Rect(10, 15, 15, 20), image.Rect(15, 10, 20, 15),
		image.Rect(14, 12, 16, 16), // overlapping contained update
		image.Rect(40, 40, 44, 44), // disconnected
	}
	r, ok := compactDeltaRects(hints, bounds)
	if !ok || len(r) != 2 {
		t.Fatalf("not compact: %v", r)
	}
	if r[0] != image.Rect(10, 10, 20, 20) || r[1] != hints[5] {
		t.Fatalf("invalid merged regions: %v", r)
	}
	r, ok = compactDeltaRects(hints[:2], bounds)
	if !ok || len(r) != 2 {
		t.Fatalf("merged across a hole: %v", r)
	}
}
