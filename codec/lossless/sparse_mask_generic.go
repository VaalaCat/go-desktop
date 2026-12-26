//go:build !amd64 || purego

package lossless

const sparseMaskFast = false

func sparseRowMask(dst, a, b []byte) { sparseRowMaskPortable(dst, a, b) }
