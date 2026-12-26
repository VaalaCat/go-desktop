//go:build !amd64 || purego

package lossless

func decodeANSLanesNative(dst, data []byte, table *[resANSTotal]uint32, states *[4]uint32) (bool, bool) {
	return false, false
}
