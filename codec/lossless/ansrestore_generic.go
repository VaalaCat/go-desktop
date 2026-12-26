//go:build !amd64 || purego

package lossless

func restoreResidualNative(dst, g, r, b []byte) int { return 0 }
