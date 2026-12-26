package lossless

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestSelectorRowNativeExact(t *testing.T) {
	// Exhaust every legal four-pixel selector pattern, including all
	// mixed-reference and literal group arrangements, for both formats.
	var mask []byte
	for i := 0; i < 256; i++ {
		v := byte(i)
		if v&(v>>1)&0x55 == 0 {
			mask = append(mask, v)
		}
	}
	rng := rand.New(rand.NewSource(187))
	for _, bpp := range []int{3, 4} {
		first, second := make([]byte, len(mask)*16), make([]byte, len(mask)*16)
		rng.Read(first)
		rng.Read(second)
		expected := bytes.Clone(first)
		var values []byte
		for i, m := range mask {
			for lane := 0; lane < 4; lane++ {
				off := i*16 + lane*4
				switch m >> uint(lane*2) & 3 {
				case 1:
					copy(expected[off:off+4], second[off:off+4])
				case 2:
					for j := 0; j < bpp; j++ {
						v := byte(rng.Intn(256))
						values = append(values, v)
						expected[off+j] = v
					}
					if bpp == 3 {
						expected[off+3] = 255
					}
				}
			}
		}
		withGuard := bytes.Repeat([]byte{0xC3}, len(expected)+16)
		dst := withGuard[8 : 8+len(expected) : 8+len(expected)]
		consumed, used := applyFullSelectorRow(dst, first, second, mask, values[:len(values):len(values)], bpp)
		if !used {
			t.Skip("native row decoder unavailable")
		}
		if consumed != len(values) || !bytes.Equal(dst, expected) {
			t.Fatalf("native selector decode disagrees: bpp=%d consumed=%d want=%d", bpp, consumed, len(values))
		}
		if !bytes.Equal(withGuard[:8], bytes.Repeat([]byte{0xC3}, 8)) || !bytes.Equal(withGuard[len(withGuard)-8:], bytes.Repeat([]byte{0xC3}, 8)) {
			t.Fatal("native row decoder wrote outside output")
		}
	}
}
