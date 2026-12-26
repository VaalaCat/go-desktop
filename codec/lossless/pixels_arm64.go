//go:build arm64 && !purego

package lossless

// ARM64 Advanced SIMD is part of the supported Go ARM64 baseline. The
// accelerated loops operate only on complete groups; Go handles all tails.
// Neither kernel allocates or modifies its source.
//
//go:noescape
func pack24NEON(dst, src []byte, rgb uint64)

//go:noescape
func gradientRowNEON(dst, row, prev []byte)

func PackRGB24(dst, src []byte) { pack24Native(dst, src, true) }
func PackBGR24(dst, src []byte) { pack24Native(dst, src, false) }
func pack24Native(dst, src []byte, rgb bool) {
	n := len(src) &^ 63
	if n >= 64 {
		order := uint64(0)
		if rgb {
			order = 1
		}
		k := n / 4 * 3
		pack24NEON(dst[:k], src[:n], order)
		dst, src = dst[k:], src[n:]
	}
	Pack24Portable(dst, src, rgb)
}

func GradientRGBRow(out, row, prev []byte) {
	n := (len(row)/4 - 1) &^ 3
	if n >= 4 {
		gradientRowNEON(out[3:3+n*3], row[:4+n*4], prev[:4+n*4])
		GradientRowPortable(out, row, prev, n+1)
	} else {
		GradientRowPortable(out, row, prev, 1)
	}
}

// Until latency/throughput has been measured on physical ARM64, keep the
// existing portable compression level. Accelerating prediction alone does
// not establish that level 8 deflate is the right latency trade-off.
func DefaultDenseGradientLevel() int { return 1 }

// Portable inverse remains available on ARM64 until a native kernel passes
// physical-device performance verification.
func decodeGradientNative(row, prev, in []byte) int { return 1 }

func ExpandBGR24(dst, src []byte) { ExpandBGR24Portable(dst, src) }
