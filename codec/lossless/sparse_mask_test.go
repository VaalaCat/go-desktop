package lossless

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestSparseMaskAllGroupsUnaligned(t *testing.T) {
	rng := rand.New(rand.NewSource(2026))
	for align := 0; align < 16; align++ {
		for n := 1; n < 137; n++ {
			a := make([]byte, n*32+align)
			rng.Read(a)
			b := bytes.Clone(a)
			for j := 0; j < n; j++ {
				if j%3 == 0 {
					b[align+j*32+(j%32)] ^= 31
				}
			}
			want := bytes.Repeat([]byte{0xcc}, n+8)
			got := bytes.Clone(want)
			sparseRowMaskPortable(want[:n], a[align:], b[align:])
			sparseRowMask(got[:n], a[align:], b[align:])
			if !bytes.Equal(want, got) {
				t.Fatal("mask or tail mismatch", align, n)
			}
		}
	}
}
