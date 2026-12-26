package frame

import (
	"bytes"
	"image"
)

// SolidBGRA verifies every byte. A cheap sample rejects typical heterogeneous
// content before scanning, but never accepts color on samples alone.
// The PixelReader must already be validated.
func SolidBGRA(src PixelReader, r image.Rectangle) ([4]byte, bool) {
	var c [4]byte
	if src == nil || r.Empty() || !r.In(src.Bounds()) {
		return c, false
	}
	first := src.Row(r.Min.Y, r.Min.X, r.Dx())
	copy(c[:], first[:4])
	for _, p := range [3]image.Point{{X: r.Max.X - 1, Y: r.Min.Y}, {X: r.Min.X, Y: r.Max.Y - 1}, {X: r.Max.X - 1, Y: r.Max.Y - 1}} {
		if !bytes.Equal(c[:], src.Row(p.Y, p.X, 1)) {
			return c, false
		}
	}
	for i := 4; i < len(first); i += 4 {
		if !bytes.Equal(c[:], first[i:i+4]) {
			return c, false
		}
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		if !bytes.Equal(first, src.Row(y, r.Min.X, r.Dx())) {
			return c, false
		}
	}
	return c, true
}
