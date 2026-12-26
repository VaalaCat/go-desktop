//go:build wasm && goexperiment.simd && !purego

package frame

import "simd/archsimd"

// Optional Go 1.27 SIMD128 path. A normal build keeps the scalar code;
// no experimental build flag or SIMD-capable browser is required by default.
func swapRedBlueNative(dst, src []byte, opaque bool) int {
	n := len(src) &^ 15
	var alpha uint32
	if opaque {
		alpha = 0xff000000
	}
	mask := archsimd.BroadcastUint32x4(0xff00ff00)
	rb := archsimd.BroadcastUint32x4(0xff)
	rbHigh := archsimd.BroadcastUint32x4(0xff0000)
	a := archsimd.BroadcastUint32x4(alpha)
	for i := 0; i < n; i += 16 {
		p := archsimd.LoadUint8x16(src[i:]).ReshapeToUint32s()
		x := p.And(mask).Or(p.And(rb).ShiftAllLeft(16)).Or(p.And(rbHigh).ShiftAllRight(16)).Or(a)
		x.ReshapeToUint8s().Store(dst[i:])
	}
	return n
}
