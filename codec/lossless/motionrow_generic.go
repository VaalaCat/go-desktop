//go:build !amd64 || purego

package lossless

func applyFullSelectorRow(dst, first, second, mask, values []byte, bpp int) (int, bool) {
	return 0, false
}
