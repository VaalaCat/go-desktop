package lossless

// Portable kernels for immutable BGRA rows. All output is byte-exact RGB or
// BGR 24-bit, or Tight's specified clipped gradient residual. Callers provide
// enough destination bytes; input is never modified.
func Pack24Portable(dst, src []byte, rgb bool) {
	if rgb {
		for i, j := 0, 0; i < len(src); i, j = i+4, j+3 {
			dst[j], dst[j+1], dst[j+2] = src[i+2], src[i+1], src[i]
		}
	} else {
		for i, j := 0, 0; i < len(src); i, j = i+4, j+3 {
			dst[j], dst[j+1], dst[j+2] = src[i], src[i+1], src[i+2]
		}
	}
}
func GradientRowPortable(out, row, prev []byte, start int) {
	for x := start; x < len(row)/4; x++ {
		i, j := x*4, x*3
		out[j] = row[i+2] - ClampPredictor(row[i-2], prev[i+2], prev[i-2])
		out[j+1] = row[i+1] - ClampPredictor(row[i-3], prev[i+1], prev[i-3])
		out[j+2] = row[i] - ClampPredictor(row[i-4], prev[i], prev[i-4])
	}
}
