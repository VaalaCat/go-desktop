package frame

import "encoding/binary"

// SwapRedBlue converts packed 32-bit BGRA <-> RGBA, preserving green and
// alpha (or explicitly making alpha opaque). It is safe in-place or with
// disjoint slices. Other partial overlap is not supported. A malformed
// pixel length or short destination is a programming error. Stable builds
// use architecture-specific acceleration and an exact portable tail.
func SwapRedBlue(dst, src []byte, opaque bool) {
	if len(src)%4 != 0 || len(dst) < len(src) {
		panic("frame: invalid packed four-channel pixel layout")
	}
	n := swapRedBlueNative(dst, src, opaque)
	swapRedBluePortable(dst[n:], src[n:], opaque)
}
func swapRedBluePortable(dst, src []byte, opaque bool) {
	var alpha uint32
	if opaque {
		alpha = 0xff000000
	}
	for i := 0; i < len(src); i += 4 {
		v := binary.LittleEndian.Uint32(src[i : i+4])
		x := (v & 0xff00ff00) | ((v & 0xff) << 16) | ((v >> 16) & 0xff) | alpha
		binary.LittleEndian.PutUint32(dst[i:i+4], x)
	}
}
