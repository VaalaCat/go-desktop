//go:build amd64 && !purego

package frame

import "golang.org/x/sys/cpu"

//go:noescape
func swapRedBlueSSSE3(dst, src []byte, alpha uint64)

func swapRedBlueNative(dst, src []byte, opaque bool) int {
	if !cpu.X86.HasSSSE3 {
		return 0
	}
	n := len(src) &^ 15
	if n < 16 {
		return 0
	}
	var a uint64
	if opaque {
		a = 1
	}
	swapRedBlueSSSE3(dst[:n], src[:n], a)
	return n
}
