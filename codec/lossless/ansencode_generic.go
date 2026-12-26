//go:build !amd64 || purego

package lossless

func encodeANSLanesNative(plane, scratch []byte, table *[256]ansEncoderSymbol, states *[4]uint32) (int, bool) {
	return 0, false
}
