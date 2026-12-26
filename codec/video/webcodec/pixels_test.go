package webcodec

import (
	"bytes"
	"math/rand"
	"testing"

	"github.com/VaalaCat/go-desktop/frame"
)

func TestPackedBGRAVisibleBytesAndScratchReuse(t *testing.T) {
	buf := &frame.Buffer{Width: 4, Height: 3, Stride: 16, Pix: make([]byte, 48+19)}
	rng := rand.New(rand.NewSource(17))
	rng.Read(buf.Pix)
	pix, scratch := packedBGRA(buf, nil)
	if len(pix) != 48 || cap(pix) != 48 || &pix[0] != &buf.Pix[0] || scratch != nil {
		t.Fatal("packed frame was unnecessarily copied")
	}
	buf = &frame.Buffer{Width: 4, Height: 3, Stride: 20, Pix: make([]byte, 60)}
	rng.Read(buf.Pix)
	original := bytes.Clone(buf.Pix)
	want := append(append(bytes.Clone(buf.Pix[:16]), buf.Pix[20:36]...), buf.Pix[40:56]...)
	pix, scratch = packedBGRA(buf, nil)
	if !bytes.Equal(pix, want) || !bytes.Equal(buf.Pix, original) {
		t.Fatal("packed padding or changed input")
	}
	old := &scratch[0]
	rng.Read(buf.Pix)
	want = append(append(bytes.Clone(buf.Pix[:16]), buf.Pix[20:36]...), buf.Pix[40:56]...)
	pix, scratch = packedBGRA(buf, scratch)
	if &scratch[0] != old || !bytes.Equal(pix, want) {
		t.Fatal("scratch not reused or stale")
	}
}

func BenchmarkPackedBGRA1080p(b *testing.B) {
	for _, tc := range []struct {
		name    string
		padding int
		reuse   bool
	}{
		{"packed/previous", 0, false},
		{"packed/borrow", 0, true},
		{"padded/previous", 32, false},
		{"padded/reuse", 32, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			stride := 1920*4 + tc.padding
			buf := &frame.Buffer{Width: 1920, Height: 1080, Stride: stride, Pix: make([]byte, stride*1080)}
			var scratch, pix []byte
			b.ReportAllocs()
			// The borrowed path moves no bytes and should not be reported
			// as an invented memory-throughput measurement.
			if tc.reuse && tc.padding != 0 {
				_, scratch = packedBGRA(buf, nil)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if tc.reuse {
					pix, scratch = packedBGRA(buf, scratch)
				} else {
					pix = make([]byte, 1920*1080*4)
					for y := 0; y < 1080; y++ {
						copy(pix[y*1920*4:], buf.Row(y, 0, 1920))
					}
				}
			}
			if len(pix) != 1920*1080*4 {
				b.Fatal("bad buffer")
			}
		})
	}
}
