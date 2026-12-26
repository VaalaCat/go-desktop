//go:build amd64 && !purego

package frame

import "golang.org/x/sys/cpu"

//go:noescape
func equalTile128AVX2(a, b []byte, strideA, strideB, rows int) bool

// Only complete 32-pixel rows use this vectorized proof. The surrounding
// geometry checks in flatTileEqual establish accessible row bounds.
func flatTileNative(a, b []byte, strideA, strideB, width, height int) (bool, bool) {
	if width != 128 || height < 8 || !cpu.X86.HasAVX2 {
		return false, false
	}
	return equalTile128AVX2(a, b, strideA, strideB, height), true
}
