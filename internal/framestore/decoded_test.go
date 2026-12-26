package framestore

import (
	"bytes"
	"image"
	"math/rand"
	"sync"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func decodedFixture(w, h int) *frame.Buffer {
	b, _ := frame.New(w, h, 0)
	rand.New(rand.NewSource(783)).Read(b.Pix) // include nonopaque bytes: exact storage contract
	return b
}

func assertDecoded(t *testing.T, got frame.PixelReader, want *frame.Buffer) {
	t.Helper()
	if got.Bounds() != want.Bounds() || !bytes.Equal(frame.ClonePixels(got).Pix, want.Clone().Pix) {
		t.Fatal("decoded snapshot differs")
	}
}

func TestDecodedSnapshotSparseAndRetention(t *testing.T) {
	b := decodedFixture(193, 129)
	original := b.Clone()
	first := DecodedSnapshot(nil, b, nil, nil)
	for i := 0; i < 24; i++ {
		r := image.Rect(15+i, 17, 45+i, 23)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := range b.Row(y, r.Min.X, r.Dx()) {
				b.Row(y, r.Min.X, r.Dx())[x] = byte(i + x + y)
			}
		}
		next := DecodedSnapshot(first, b, []image.Rectangle{r}, nil)
		assertDecoded(t, next, b)
		if !frame.SharesRegion(next, first, image.Rect(0, 64, 193, 80)) {
			t.Fatal("unchanged band not shared")
		}
		if i == 0 {
			assertDecoded(t, first, original)
		}
		first = next
	}
	want := b.Clone()
	next := DecodedSnapshot(first, b, nil, nil)
	clear(b.Pix)
	assertDecoded(t, next, want)
}

func TestDecodedSnapshotOverlappingDamageAndCopy(t *testing.T) {
	b := decodedFixture(256, 128)
	original := b.Clone()
	prior := DecodedSnapshot(nil, b, nil, nil)
	r := image.Rect(0, 0, 256, 96)
	move := frame.CopyRegion{Destination: r, Source: image.Pt(0, 32)}
	copy(b.Pix[:96*b.Stride], b.Pix[32*b.Stride:])
	// A later raw rectangle overwrites one band. The CopyRect proposal
	// must never cause stale data to be reused there.
	overwritten := image.Rect(3, 19, 17, 22)
	for y := overwritten.Min.Y; y < overwritten.Max.Y; y++ {
		clear(b.Row(y, overwritten.Min.X, overwritten.Dx()))
	}
	next := DecodedSnapshot(prior, b, []image.Rectangle{r, overwritten}, []frame.CopyRegion{move})
	assertDecoded(t, next, b)
	assertDecoded(t, prior, original)
	if n := next.(frame.TranslatedRowsProver).ProvenTranslatedRows(prior, image.Rect(0, 32, 256, 96), image.Pt(0, 64)); n != 64 {
		t.Fatalf("reused aligned scroll rows=%d", n)
	}
	if next.(frame.TranslatedRowsProver).ProvenTranslatedRows(prior, image.Rect(0, 16, 256, 32), image.Pt(0, 48)) != 0 {
		t.Fatal("overwritten band incorrectly shared")
	}
	// Unknown damage and resized state must fully reset.
	resized := decodedFixture(111, 77)
	assertDecoded(t, DecodedSnapshot(next, resized, nil, nil), resized)
}

func TestDecodedSnapshotRandomDamage(t *testing.T) {
	b := decodedFixture(87, 53)
	prior := DecodedSnapshot(nil, b, nil, nil)
	r := rand.New(rand.NewSource(1234))
	for i := 0; i < 100; i++ {
		old := b.Clone()
		n := 1 + r.Intn(5)
		damage := make([]image.Rectangle, 0, n)
		for j := 0; j < n; j++ {
			x, y := r.Intn(b.Width), r.Intn(b.Height)
			w, h := 1+r.Intn(b.Width-x), 1+r.Intn(b.Height-y)
			q := image.Rect(x, y, x+w, y+h)
			for yy := q.Min.Y; yy < q.Max.Y; yy++ {
				r.Read(b.Row(yy, x, w))
			}
			damage = append(damage, q)
		}
		next := DecodedSnapshot(prior, b, damage, nil)
		assertDecoded(t, prior, old)
		assertDecoded(t, next, b)
		prior = next
	}
}

func TestDecodedSnapshotConcurrentMaterialize(t *testing.T) {
	b := decodedFixture(257, 129)
	first := DecodedSnapshot(nil, b, nil, nil)
	r := image.Rect(14, 25, 23, 46)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		clear(b.Row(y, r.Min.X, r.Dx()))
	}
	retained := DecodedSnapshot(first, b, []image.Rectangle{r}, nil)
	want := b.Clone()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			for j := 0; j < 10; j++ {
				f := (frame.PixelFrame{Buffer: retained}).Materialize()
				if !bytes.Equal(f.Buffer.Pix, want.Pix) {
					t.Error("inconsistent materialization")
					return
				}
				if !bytes.Equal(frame.ClonePixels(retained).Pix, want.Pix) {
					t.Error("retained rows changed")
					return
				}
			}
		})
	}
	// The decoder can mutate and publish independently of all old readers.
	for j := 0; j < 10; j++ {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			b.Row(y, r.Min.X, r.Dx())[0] = byte(j)
		}
		first = DecodedSnapshot(first, b, []image.Rectangle{r}, nil)
	}
	wg.Wait()
	assertDecoded(t, retained, want)
}

func BenchmarkDecodedSnapshot(b *testing.B) {
	const w, h = 1920, 1080
	original := decodedFixture(w, h)
	for _, scenario := range []string{"small", "scroll", "dense"} {
		next := original.Clone()
		var damage [2][]image.Rectangle
		var copies [2][]frame.CopyRegion
		switch scenario {
		case "small":
			damage[0] = []image.Rectangle{image.Rect(100, 100, 164, 164)}
			damage[1] = damage[0]
			for y := 100; y < 164; y++ {
				clear(next.Row(y, 100, 64))
			}
		case "scroll":
			copy(next.Pix[:(h-32)*next.Stride], next.Pix[32*next.Stride:])
			clear(next.Pix[(h-32)*next.Stride:])
			damage[0] = []image.Rectangle{image.Rect(0, 0, w, h-32), image.Rect(0, h-32, w, h)}
			copies[0] = []frame.CopyRegion{{Destination: damage[0][0], Source: image.Pt(0, 32)}}
			damage[1] = []image.Rectangle{image.Rect(0, 32, w, h), image.Rect(0, 0, w, 32)}
			copies[1] = []frame.CopyRegion{{Destination: damage[1][0], Source: image.Point{}}}
		case "dense":
			clear(next.Pix)
			damage[0] = []image.Rectangle{next.Bounds()}
			damage[1] = damage[0]
		}
		frames := [2]*frame.Buffer{next, original}
		b.Run(scenario+"/clone", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				benchmarkDecodedSink = frames[i%2].Clone()
			}
		})
		b.Run(scenario+"/shared", func(b *testing.B) {
			prior := DecodedSnapshot(nil, original, nil, nil)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				prior = DecodedSnapshot(prior, frames[i%2], damage[i%2], copies[i%2])
			}
			benchmarkDecodedSink = prior
		})
		b.Run(scenario+"/flat-demand", func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Source takes this path for a sequence consumed exclusively
				// through Snapshot: freeze once in contiguous storage.
				f := DecodedSnapshot(nil, frames[i%2], damage[i%2], copies[i%2])
				benchmarkDecodedSink = (frame.PixelFrame{Buffer: f}).Materialize().Buffer
			}
		})
	}
}

var benchmarkDecodedSink frame.PixelReader
