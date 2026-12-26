package lossless

import (
	"image"

	"github.com/VaalaCat/go-desktop/frame"
)

// PackedBGRLikely is a bounded codec-routing probe. Broad per-channel symbol
// coverage and poor horizontal and temporal correlation strongly suggest
// that speculative DEFLATE is expensive and unlikely to beat a packed RGB
// literal. This is never used as proof of pixel equality or opacity.
func PackedBGRLikely(src, previous frame.PixelReader, r image.Rectangle) bool {
	if src == nil || r.Empty() || !r.In(src.Bounds()) || r.Dx() < 32 || r.Dy() < 16 || int64(r.Dx())*int64(r.Dy()) < 4096 {
		return false
	}
	var seen [3][256]bool
	var distinct [3]int
	smooth, same, near := 0, 0, 0
	usePrevious := previous != nil && previous.Bounds() == src.Bounds()
	for iy := 0; iy < 16; iy++ {
		y := r.Min.Y + (r.Dy()-1)*iy/15
		for ix := 0; ix < 16; ix++ {
			x := r.Min.X + (r.Dx()-2)*ix/15
			p := src.Row(y, x, 2)
			if len(p) != 8 || p[3] != 255 || p[7] != 255 {
				return false
			}
			total := 0
			for c := 0; c < 3; c++ {
				if !seen[c][p[c]] {
					seen[c][p[c]] = true
					distinct[c]++
				}
				d := int(p[c]) - int(p[c+4])
				if d < 0 {
					d = -d
				}
				total += d
			}
			if total == 0 {
				same++
			}
			if total <= 64 {
				smooth++
			}
			if usePrevious {
				v := previous.Row(y, x, 1)
				if len(v) != 4 {
					return false
				}
				d := 0
				for c := 0; c < 3; c++ {
					a := int(p[c]) - int(v[c])
					if a < 0 {
						a = -a
					}
					d += a
				}
				if d <= 12 {
					near++
				}
			}
			if same > 1 || smooth > 16 || near > 8 {
				return false
			}
		}
	}
	return distinct[0] >= 140 && distinct[1] >= 140 && distinct[2] >= 140
}

// ExpandBGR24Portable writes opaque BGRA from packed BGR. The caller validates
// complete pixel groups and the destination length before calling.
func ExpandBGR24Portable(dst, src []byte) {
	for i, j := 0, 0; i < len(src); i, j = i+3, j+4 {
		_ = dst[j+3]
		_ = src[i+2]
		dst[j], dst[j+1], dst[j+2], dst[j+3] = src[i], src[i+1], src[i+2], 255
	}
}
