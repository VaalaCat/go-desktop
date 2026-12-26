//go:build !amd64 || purego

package frame

func flatTileNative(a, b []byte, strideA, strideB, width, height int) (bool, bool) {
	return false, false
}
