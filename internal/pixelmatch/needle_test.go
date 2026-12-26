package pixelmatch

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestNeedleAlignedExact(t *testing.T) {
	rng := rand.New(rand.NewSource(18))
	for w := 1; w < 33; w++ {
		for k := 0; k < 150; k++ {
			hay := make([]byte, 4*80+k%4)
			_, _ = rng.Read(hay)
			if k%3 == 0 {
				for i := range hay {
					hay[i] = byte(rng.Intn(4))
				}
			}
			p := make([]byte, w*4)
			_, _ = rng.Read(p)
			switch k % 4 {
			case 0:
				copy(p, hay[k%50*4:k%50*4+len(p)])
			case 1:
				copy(p, hay[1:1+len(p)])
			case 2:
				for i := range p {
					p[i] = byte(i % 4)
				}
			}
			want := -1
			for j := 0; j+len(p) <= len(hay); j += 4 {
				if bytes.Equal(hay[j:j+len(p)], p) {
					want = j
					break
				}
			}
			if got := New(p).Index(hay); got != want {
				t.Fatal(w, k, got, want)
			}
		}
	}
}
func BenchmarkNeedle(b *testing.B) {
	// A repeated background with nonuniform glyph-like runs.
	hay := bytes.Repeat([]byte{32, 32, 32, 255}, 1920)
	rng := rand.New(rand.NewSource(12))
	p := make([]byte, 96)
	_, _ = rng.Read(p)
	for i := 0; i < len(p); i += 4 {
		p[i+3] = 255
	}
	b.Run("long", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = bytes.Index(hay, p)
		}
	})
	n := New(p)
	b.Run("bounded", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			_ = n.Index(hay)
		}
	})
}
