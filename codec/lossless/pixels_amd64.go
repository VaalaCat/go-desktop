//go:build amd64 && !purego

package lossless

import "golang.org/x/sys/cpu"

// Short or unsupported-CPU rows use the exact portable path. The assembly
// routines only receive full four-pixel groups and never read/write their tails.
// Neither requires cgo or raises the minimum supported amd64 CPU.
//
//go:noescape
func pack24SSSE3(dst, src []byte, rgb uint64)

//go:noescape
func pack24BulkSSSE3(dst, src []byte, rgb uint64)

//go:noescape
func gradientRowSSSE3(dst, row, prev []byte)

func PackRGB24(dst, src []byte) { pack24Native(dst, src, true) }
func PackBGR24(dst, src []byte) { pack24Native(dst, src, false) }
func pack24Native(dst, src []byte, rgb bool) {
	if cpu.X86.HasSSSE3 {
		order := uint64(0)
		if rgb {
			order = 1
		}
		if n := len(src) &^ 63; n >= 64 {
			k := n / 4 * 3
			pack24BulkSSSE3(dst[:k], src[:n], order)
			dst, src = dst[k:], src[n:]
		}
		if n := len(src) &^ 15; n >= 16 {
			k := n / 4 * 3
			pack24SSSE3(dst[:k], src[:n], order)
			dst, src = dst[k:], src[n:]
		}
	}
	Pack24Portable(dst, src, rgb)
}
func GradientRGBRow(out, row, prev []byte) {
	n := (len(row)/4 - 1) &^ 3 // first pixel is already handled by the caller
	if cpu.X86.HasSSSE3 && n >= 4 {
		gradientRowSSSE3(out[3:3+n*3], row[:4+n*4], prev[:4+n*4])
		GradientRowPortable(out, row, prev, n+1)
	} else {
		GradientRowPortable(out, row, prev, 1)
	}
}

// Stronger deflate is paired with the measured native predictor savings.
// Older CPUs keep the latency-oriented level; portable exact encoding has
// the same stream layout but does not take an unmeasured CPU regression.
func DefaultDenseGradientLevel() int {
	if cpu.X86.HasSSSE3 {
		return 8
	}
	return 1
}

//go:noescape
func decodeGradientRowSSSE3(row, prev, residual []byte)

// Decode complete interior pixels, leaving the final pixel to Go because
// each SIMD triplet load consumes one byte from the next pixel.
func decodeGradientNative(row, prev, in []byte) int {
	w := len(row) / 4
	if !cpu.X86.HasSSSE3 || w < 16 {
		return 1
	}
	decodeGradientRowSSSE3(row, prev, in)
	return w - 1
}

//go:noescape
func expandBGR24SSSE3(dst, src []byte)

//go:noescape
func expandBGR24BulkSSSE3(dst, src []byte)

// ExpandBGR24 reconstructs opaque BGRA rows, with an exact portable tail.
func ExpandBGR24(dst, src []byte) {
	if cpu.X86.HasSSSE3 {
		if n := len(src) / 48 * 48; n >= 48 {
			k := n / 3 * 4
			expandBGR24BulkSSSE3(dst[:k], src[:n])
			dst, src = dst[k:], src[n:]
		}
		if n := len(src) / 12 * 12; n >= 12 {
			k := n / 3 * 4
			expandBGR24SSSE3(dst[:k], src[:n])
			dst, src = dst[k:], src[n:]
		}
	}
	ExpandBGR24Portable(dst, src)
}
