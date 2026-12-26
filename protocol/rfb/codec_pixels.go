package rfb

import "github.com/VaalaCat/go-desktop/codec/lossless"

// Keep private names for protocol-specific paths and existing benchmarks;
// the byte-exact CPU kernels and optional SIMD live in the shared package.
func pack24Portable(dst, src []byte, rgb bool) { lossless.Pack24Portable(dst, src, rgb) }
func gradientRowPortable(out, row, prev []byte, start int) {
	lossless.GradientRowPortable(out, row, prev, start)
}
func packRGB24(dst, src []byte)            { lossless.PackRGB24(dst, src) }
func packBGR24(dst, src []byte)            { lossless.PackBGR24(dst, src) }
func gradientRGBRow(out, row, prev []byte) { lossless.GradientRGBRow(out, row, prev) }
func defaultDenseGradientLevel() int       { return lossless.DefaultDenseGradientLevel() }
