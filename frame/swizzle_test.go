package frame

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestSwapRedBlueExactAndInPlace(t *testing.T) {
	r := rand.New(rand.NewSource(72))
	for _, n := range []int{0, 1, 3, 4, 5, 15, 16, 17, 63, 64, 65, 1024, 1920} {
		for _, opaque := range []bool{false, true} {
			src := make([]byte, n*4+3)
			_, _ = r.Read(src)
			pix := src[1 : 1+n*4]
			want := make([]byte, len(pix))
			swapRedBluePortable(want, pix, opaque)
			dst := bytes.Repeat([]byte{0x61}, len(pix)+2)
			SwapRedBlue(dst[1:len(dst)-1], pix, opaque)
			if dst[0] != 0x61 || dst[len(dst)-1] != 0x61 || !bytes.Equal(dst[1:len(dst)-1], want) {
				t.Fatalf("n=%d opaque=%t mismatch", n, opaque)
			}
			p := bytes.Clone(pix)
			SwapRedBlue(p, p, opaque)
			if !bytes.Equal(p, want) {
				t.Fatalf("n=%d opaque=%t in-place mismatch", n, opaque)
			}
		}
	}
}
func BenchmarkSwapRedBlue(b *testing.B) {
	for _, native := range []bool{false, true} {
		name := "scalar"
		if native {
			name = "native"
		}
		b.Run(name, func(b *testing.B) {
			src := make([]byte, 1920*1080*4)
			dst := make([]byte, len(src))
			b.SetBytes(int64(len(src)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if native {
					SwapRedBlue(dst, src, true)
				} else {
					swapRedBluePortable(dst, src, true)
				}
			}
		})
	}
}
