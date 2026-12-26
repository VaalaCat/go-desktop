package framestore

import (
	"bytes"
	"context"
	"image"
	"math/rand"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestOwnedFullShiftReuseExactAndBoundedOwnership(t *testing.T) {
	const w, h = 320, 181
	s := NewStore(0)
	defer s.Close()
	rng := rand.New(rand.NewSource(8))
	p := make([]byte, w*h*4)
	rng.Read(p)
	if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	first, _, _ := s.PixelSnapshot(context.Background())
	firstBytes := bytes.Clone(first.Materialize().Buffer.Pix)
	prior := first
	for n := 0; n < 10; n++ {
		// Both directions and multiple aligned offsets, including partial final
		// band. Random replacement strips make false sample matches unlikely.
		dy := bandHeight
		if n%3 == 1 {
			dy = -2 * bandHeight
		}
		raw := make([]byte, w*h*4)
		rng.Read(raw)
		old := prior.Materialize().Buffer.Pix
		if dy > 0 {
			copy(raw, old[dy*w*4:])
		} else {
			copy(raw[-dy*w*4:], old[:(h+dy)*w*4])
		}
		expected := bytes.Clone(raw)
		opaque(expected)
		if e := s.PublishOwnedBGRA(raw, w, h, time.Time{}); e != nil {
			t.Fatal(e)
		}
		next, _, _ := s.PixelSnapshot(context.Background())
		if next.Sequence != prior.Sequence+1 {
			t.Fatal("missing change")
		}
		a, z := prior.Buffer.(*rows), next.Buffer.(*rows)
		shared := 0
		for i, b := range z.bands {
			j := i + dy/bandHeight
			if j >= 0 && j < len(a.bands) && b == a.bands[j] {
				shared++
			} else if &b.data[0] == &raw[i*bandHeight*w*4] {
				t.Fatal("partial unmatched band pins full native reply")
			}
		}
		if shared < len(z.bands)/2 {
			t.Fatalf("expected exact translated band reuse, got %d/%d (dy=%d)", shared, len(z.bands), dy)
		}
		hint, ok := z.VerticalCopyHint(a, z.Bounds())
		if !ok || hint != dy {
			t.Fatalf("unexpected shared motion hint %d, %t want %d", hint, ok, dy)
		}
		// Proof prefixes must correspond to exact byte identity across
		// both signs and partially valid last bands.
		for y := max(0, -dy); y < min(h, h-dy); y++ {
			rect := image.Rect(13, y, w-13, min(h, h-dy))
			n := z.ProvenTranslatedRows(a, rect, rect.Min.Add(image.Pt(0, dy)))
			if n < 0 || n > rect.Dy() {
				t.Fatal("invalid prefix", n)
			}
			for j := 0; j < n; j++ {
				if !bytes.Equal(z.Row(y+j, 13, w-26), a.Row(y+j+dy, 13, w-26)) {
					t.Fatal("false translated proof", dy, y, j)
				}
			}
			if z.ProvenTranslatedRows(a, rect, rect.Min.Add(image.Pt(1, dy))) != 0 {
				t.Fatal("different columns proved")
			}
		}
		copies, repairs := frame.PlanVerticalCopies(a, z, []image.Rectangle{z.Bounds()}, 256)
		if len(copies) == 0 {
			t.Fatal("persistent scroll plan did not select copy")
		}
		rebuilt := a.Materialize().Clone()
		for _, c := range copies {
			for y := c.Destination.Min.Y; y < c.Destination.Max.Y; y++ {
				copy(rebuilt.Row(y, c.Destination.Min.X, c.Destination.Dx()), a.Row(c.Source.Y+y-c.Destination.Min.Y, c.Source.X, c.Destination.Dx()))
			}
		}
		for _, r := range repairs {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				copy(rebuilt.Row(y, r.Min.X, r.Dx()), z.Row(y, r.Min.X, r.Dx()))
			}
		}
		if !bytes.Equal(rebuilt.Pix, z.Materialize().Pix) {
			t.Fatal("exact scroll plan mismatch")
		}
		if !bytes.Equal(next.Materialize().Buffer.Pix, expected) {
			t.Fatal("pixels lost in shifted reuse")
		}
		hints, ok := next.DamageSince(prior.Sequence)
		if !ok {
			t.Fatal("missing damage")
		}
		for y := 0; y < h; y++ {
			a, z := prior.Buffer.Row(y, 0, w), next.Buffer.Row(y, 0, w)
			for x := 0; x < w; x++ {
				if bytes.Equal(a[x*4:x*4+4], z[x*4:x*4+4]) {
					continue
				}
				in := false
				for _, r := range hints {
					in = in || image.Pt(x, y).In(r)
				}
				if !in {
					t.Fatal("translated band excluded from damage")
				}
			}
		}
		prior = next
	}
	if !bytes.Equal(first.Materialize().Buffer.Pix, firstBytes) {
		t.Fatal("retained original frame mutated")
	}
}
func TestOwnedFullStaticAndFalseSampleMatches(t *testing.T) {
	const w, h = 384, 256
	s := NewStore(0)
	defer s.Close()
	p := scrollFixture(w, h)
	if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	a, ch, _ := s.PixelSnapshot(context.Background())
	p = scrollFixture(w, h)
	if e := s.PublishOwnedBGRA(p, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	b, _, _ := s.PixelSnapshot(context.Background())
	if b.Sequence != a.Sequence || b.Buffer != a.Buffer {
		t.Fatal("same visible pixels generated new sequence")
	}
	select {
	case <-ch:
		t.Fatal("static change notification")
	default:
	}
	// An adversarial shift-like sample with unrelated pixels outside the
	// sampled spans must never adopt mismatched bands or skip differences.
	raw := scrollNext(p, w, h, 16, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < 64; x++ {
			raw[(y*w+x)*4] ^= 0x55
		}
	}
	want := bytes.Clone(raw)
	opaque(want)
	if e := s.PublishOwnedBGRA(raw, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	next, _, _ := s.PixelSnapshot(context.Background())
	if !bytes.Equal(next.Materialize().Buffer.Pix, want) {
		t.Fatal("sample falsely accepted as exact")
	}
	// Truly unchanged bands should share after a small owned full capture;
	// altered region must not be marked shared.
	raw = bytes.Clone(want)
	raw[(20*w+20)*4] ^= 1
	if e := s.PublishOwnedBGRA(raw, w, h, time.Time{}); e != nil {
		t.Fatal(e)
	}
	last, _, _ := s.PixelSnapshot(context.Background())
	if !frame.SharesRegion(next.Buffer, last.Buffer, image.Rect(0, 64, w, h)) || frame.SharesRegion(next.Buffer, last.Buffer, image.Rect(20, 20, 21, 21)) {
		t.Fatal("same-position identity proof incorrect")
	}
}
