package lossless

import (
	"bytes"
	"encoding/binary"
)

// sparseRowMaskPortable compares complete eight-pixel BGRA groups. A set
// bit means the corresponding pixel differs (including alpha).
func sparseRowMaskPortable(dst, a, b []byte) {
	for k := range dst {
		start := k * 32
		a, b := a[start:start+32], b[start:start+32]
		if bytes.Equal(a, b) {
			dst[k] = 0
			continue
		}
		var m byte
		for i := 0; i < 8; i++ {
			j := i * 4
			if binary.LittleEndian.Uint32(a[j:]) != binary.LittleEndian.Uint32(b[j:]) {
				m |= 1 << i
			}
		}
		dst[k] = m
	}
}
