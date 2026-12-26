package frame

import (
	"bytes"
	"image"
)

// ChangedBounds finds an exact conservative bounding box of different BGRA
// pixels. It first finds changed row extrema, then shrinks columns using
// binary prefix/suffix equality. Interior pixels need not be classified
// here; the later move/repair planner still verifies them exactly.
// False means incompatible inputs. A true empty rectangle means equal.
func ChangedBounds(prev, cur PixelReader) (image.Rectangle, bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() {
		return image.Rectangle{}, false
	}
	b := cur.Bounds()
	if b.Empty() {
		return image.Rectangle{}, false
	}
	w := b.Dx()
	pair := newRowPair(prev, cur, w)
	shared, _ := prev.(SharedPixelReader)
	rowEqual := func(y int) bool {
		if shared != nil && shared.SharesRegion(cur, image.Rect(b.Min.X, y, b.Max.X, y+1)) {
			return true
		}
		a, z := pair.rows(y, y, b.Min.X, w)
		return bytes.Equal(a, z)
	}
	top := b.Min.Y
	for top < b.Max.Y && rowEqual(top) {
		top++
	}
	if top == b.Max.Y {
		return image.Rectangle{}, true
	}
	bottom := b.Max.Y
	for bottom > top+1 && rowEqual(bottom-1) {
		bottom--
	}
	left, right := w, 0
	for y := top; y < bottom; y++ {
		a, z := pair.rows(y, y, b.Min.X, w)
		if len(a) != w*4 || len(z) != w*4 {
			return image.Rectangle{}, false
		}
		// Prefix equality is monotonic: binary search the longest exact
		// prefix only when it can extend the global left bound.
		if left > 0 && !bytes.Equal(a[:left*4], z[:left*4]) {
			lo, hi := 0, left
			for lo < hi {
				m := (lo + hi + 1) / 2
				if bytes.Equal(a[:m*4], z[:m*4]) {
					lo = m
				} else {
					hi = m - 1
				}
			}
			left = lo
		}
		// Search the smallest start of an exact suffix, if it can extend
		// the global right bound. No interior scan or pixel hash assumed.
		if right < w && !bytes.Equal(a[right*4:], z[right*4:]) {
			lo, hi := right, w
			for lo < hi {
				m := (lo + hi) / 2
				if bytes.Equal(a[m*4:], z[m*4:]) {
					hi = m
				} else {
					lo = m + 1
				}
			}
			right = lo
		}
		if left == 0 && right == w {
			break
		}
	}
	if left >= right {
		return image.Rectangle{}, false
	}
	return image.Rect(b.Min.X+left, top, b.Min.X+right, bottom), true
}
