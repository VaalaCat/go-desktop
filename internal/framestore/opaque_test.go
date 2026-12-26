package framestore

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestOpaqueNormalizesUnalignedExactBounds(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for off := 0; off < 32; off++ {
		for _, n := range []int{0, 4, 8, 12, 16, 20, 32, 48, 60, 64, 68, 76, 80, 124, 128, 132, 256, 260, 1020, 1024, 4096, 4092} {
			got := make([]byte, off+n+33)
			rng.Read(got)
			want := append([]byte(nil), got...)
			for i := off + 3; i < off+n; i += 4 {
				want[i] = 255
			}
			opaque(got[off : off+n])
			if !bytes.Equal(got, want) {
				t.Fatalf("opaque mismatch at offset %d length %d", off, n)
			}
		}
	}
}

func BenchmarkOpaque4K(b *testing.B) {
	p := make([]byte, 3840*2160*4)
	b.SetBytes(int64(len(p)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		opaque(p)
	}
}
