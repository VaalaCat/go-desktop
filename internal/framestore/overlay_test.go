package framestore

import (
	"bytes"
	"context"
	"image"
	"math/rand"
	"testing"
	"time"
)

func TestBoundedSparsePatchesRandomOwnership(t *testing.T) {
	const w, h = 377, 177
	s := NewStore(0)
	defer s.Close()
	expected := make([]byte, w*h*4)
	for i := 3; i < len(expected); i += 4 {
		expected[i] = 255
	}
	if err := s.PublishBGRA(expected, w*4, w, h, time.Time{}); err != nil {
		t.Fatal(err)
	}
	first, _, _ := s.PixelSnapshot(context.Background())
	rng := rand.New(rand.NewSource(48))
	for n := 0; n < 200; n++ {
		x, y := rng.Intn(w), rng.Intn(h)
		rw, rh := min(w-x, rng.Intn(90)+1), min(h-y, rng.Intn(50)+1)
		r := image.Rect(x, y, x+rw, y+rh)
		p := make([]byte, rw*rh*4)
		rng.Read(p)
		for i := 3; i < len(p); i += 4 {
			p[i] = 255
		}
		for yy := 0; yy < rh; yy++ {
			copy(expected[((y+yy)*w+x)*4:((y+yy)*w+x+rw)*4], p[yy*rw*4:(yy+1)*rw*4])
		}
		if n%2 == 0 {
			if err := s.PublishOwnedPatch(p, r, time.Time{}); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := s.PublishPatch(p, rw*4, r, time.Time{}); err != nil {
				t.Fatal(err)
			}
			clear(p)
		}
		f, _, err := s.PixelSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for i, b := range f.Buffer.(*rows).bands {
			if b.depth > maxBandDepth {
				t.Fatalf("band %d exceeded depth", i)
			}
		}
		if n%5 == 0 {
			if got := f.Materialize().Buffer.Pix; !bytes.Equal(got, expected) {
				t.Fatalf("materialization differs after patch %d", n)
			}
			for k := 0; k < 20; k++ {
				xx, yy := rng.Intn(w), rng.Intn(h)
				ww := rng.Intn(w-xx) + 1
				if !bytes.Equal(f.Buffer.Row(yy, xx, ww), expected[(yy*w+xx)*4:(yy*w+xx+ww)*4]) {
					t.Fatalf("mixed span mismatch %d", n)
				}
			}
			// Idempotent full capture exercises segmented RGB comparisons.
			seq := f.Sequence
			if err := s.PublishBGRA(expected, w*4, w, h, time.Time{}); err != nil {
				t.Fatal(err)
			}
			again, _, _ := s.PixelSnapshot(context.Background())
			if seq != again.Sequence {
				t.Fatal("identical reconciliation emitted update")
			}
		}
	}
	for i, v := range first.Materialize().Buffer.Pix {
		if i%4 == 3 {
			if v != 255 {
				t.Fatal("old alpha changed")
			}
		} else if v != 0 {
			t.Fatal("old snapshot mutated")
		}
	}
}
func TestOwnedSparsePatchAdoptsNativeAllocation(t *testing.T) {
	s := NewStore(0)
	defer s.Close()
	if err := s.PublishBGRA(make([]byte, 200*32*4), 200*4, 200, 32, time.Time{}); err != nil {
		t.Fatal(err)
	}
	p := make([]byte, 8*8*4)
	for i := 0; i < len(p); i += 4 {
		p[i] = 42
	}
	if err := s.PublishOwnedPatch(p, image.Rect(10, 2, 18, 10), time.Time{}); err != nil {
		t.Fatal(err)
	}
	f, _, _ := s.PixelSnapshot(context.Background())
	r := f.Buffer.Row(2, 10, 8)
	if &r[0] != &p[0] || r[0] != 42 || r[3] != 255 {
		t.Fatal("owned payload copied or not normalized")
	}
}

func TestDisjointBatchOneSequence(t *testing.T) {
	s := NewStore(0)
	defer s.Close()
	if e := s.PublishBGRA(make([]byte, 1920*1080*4), 1920*4, 1920, 1080, time.Time{}); e != nil {
		t.Fatal(e)
	}
	a, ch, _ := s.PixelSnapshot(context.Background())
	r1, r2 := image.Rect(1540, 250, 1796, 378), image.Rect(120, 900, 152, 932)
	mk := func(r image.Rectangle) Patch {
		p := make([]byte, r.Dx()*r.Dy()*4)
		for i := 0; i < len(p); i += 4 {
			p[i] = 123
		}
		return Patch{Rect: r, Pix: p, Stride: r.Dx() * 4, Owned: true}
	}
	if e := s.PublishPatches([]Patch{mk(r1), mk(r2)}, time.Time{}); e != nil {
		t.Fatal(e)
	}
	b, _, _ := s.PixelSnapshot(context.Background())
	if b.Sequence != a.Sequence+1 || b.DamageBase != a.Sequence {
		t.Fatal("batch published multiple frames")
	}
	select {
	case <-ch:
	default:
		t.Fatal("no notification")
	}
	if b.Buffer.Row(377, 1795, 1)[0] != 123 || b.Buffer.Row(931, 151, 1)[0] != 123 || b.Buffer.Row(800, 1000, 1)[0] != 0 {
		t.Fatal("incorrect disjoint patch")
	}
}
