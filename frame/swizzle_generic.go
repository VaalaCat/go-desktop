//go:build purego || (!amd64 && !arm64 && (!wasm || !goexperiment.simd))

package frame

func swapRedBlueNative(dst, src []byte, opaque bool) int { return 0 }
