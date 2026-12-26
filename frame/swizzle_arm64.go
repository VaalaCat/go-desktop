//go:build arm64 && !purego

package frame

//go:noescape
func swapRedBlueNEON(dst, src []byte, alpha uint64)

func swapRedBlueNative(dst, src []byte, opaque bool) int {
	n := len(src) &^ 15
	if n < 16 {
		return 0
	}
	var a uint64
	if opaque {
		a = 1
	}
	swapRedBlueNEON(dst[:n], src[:n], a)
	return n
}
