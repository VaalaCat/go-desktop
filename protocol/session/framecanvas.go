package session

import (
	"image"
	"sort"

	"github.com/VaalaCat/go-desktop/frame"
)

// preserveUnchanged constructs an independent immutable candidate without
// copying pixels that the incoming rectangles will completely overwrite.
// For small/sparse damage a contiguous Clone is faster. For large updates,
// sweep vertical rect boundaries and copy only the horizontal complement.
// This also supports overlapping delta rects (their order is still preserved
// by Apply); no caller-owned previous pixels are modified.
func preserveUnchanged(previous *frame.Buffer, parts []frameRect, area int64, maxPixels int) (*frame.Buffer, error) {
	return preserveInto(previous, nil, parts, area, maxPixels)
}
func preserveInto(previous, dst *frame.Buffer, parts []frameRect, area int64, maxPixels int) (*frame.Buffer, error) {
	w, h := previous.Width, previous.Height
	if area < int64(w)*int64(h)/2 || len(parts) > 64 {
		if dst == nil {
			return previous.Clone(), nil
		}
		if previous.Stride == w*4 && dst.Stride == w*4 {
			copy(dst.Pix, previous.Pix)
		} else {
			for y := 0; y < h; y++ {
				copy(dst.Row(y, 0, w), previous.Row(y, 0, w))
			}
		}
		return dst, nil
	}
	if dst == nil {
		var err error
		dst, err = frame.New(w, h, maxPixels)
		if err != nil {
			return nil, err
		}
	}
	bounds := make([]int, 0, 2*len(parts)+2)
	bounds = append(bounds, 0, h)
	for _, p := range parts {
		bounds = append(bounds, p.r.Min.Y, p.r.Max.Y)
	}
	sort.Ints(bounds)
	active := make([]image.Rectangle, 0, len(parts))
	for i := 0; i+1 < len(bounds); i++ {
		top, bottom := bounds[i], bounds[i+1]
		if top == bottom {
			continue
		}
		active = active[:0]
		for _, p := range parts {
			if p.r.Min.Y <= top && p.r.Max.Y >= bottom {
				active = append(active, p.r)
			}
		}
		sort.Slice(active, func(i, j int) bool { return active[i].Min.X < active[j].Min.X })
		x := 0
		copySpan := func(left, right int) {
			if left >= right {
				return
			}
			if left == 0 && right == w && previous.Stride == w*4 {
				copy(dst.Pix[top*w*4:bottom*w*4], previous.Pix[top*w*4:bottom*w*4])
				return
			}
			for y := top; y < bottom; y++ {
				copy(dst.Row(y, left, right-left), previous.Row(y, left, right-left))
			}
		}
		for _, r := range active {
			copySpan(x, r.Min.X)
			x = max(x, r.Max.X)
		}
		copySpan(x, w)
	}
	return dst, nil
}

// syncBorrowedSpare repairs only the pixels that changed since the spare
// was the previous committed frame, excluding destinations that the current
// complete rectangle operations will overwrite. Every codec writes its
// full destination from literals or immutable references. On any failure
// the caller invalidates this proof before retrying.
func syncBorrowedSpare(dst, current *frame.Buffer, dirty []image.Rectangle, incoming []frameRect) {
	w := current.Width
	copyRegion := func(r image.Rectangle) {
		if r.Min.X == 0 && r.Dx() == w && current.Stride == w*4 && dst.Stride == w*4 {
			copy(dst.Pix[r.Min.Y*w*4:r.Max.Y*w*4], current.Pix[r.Min.Y*w*4:r.Max.Y*w*4])
			return
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			copy(dst.Row(y, r.Min.X, r.Dx()), current.Row(y, r.Min.X, r.Dx()))
		}
	}
	// Bounded subtraction is profitable for moving windows or repeated
	// broad damage. Small marker updates use a direct copy instead.
	var a, b [64]image.Rectangle
	for _, r := range dirty {
		if r.Dx()*r.Dy() < 4096 || len(incoming) > 16 {
			copyRegion(r)
			continue
		}
		a[0] = r
		remaining, next := a[:1], b[:0]
		bounded := true
		for _, p := range incoming {
			next = next[:0]
			for _, q := range remaining {
				i := q.Intersect(p.r)
				if i.Empty() {
					if len(next) == cap(next) {
						bounded = false
						break
					}
					next = append(next, q)
					continue
				}
				for _, s := range [...]image.Rectangle{
					image.Rect(q.Min.X, q.Min.Y, q.Max.X, i.Min.Y),
					image.Rect(q.Min.X, i.Max.Y, q.Max.X, q.Max.Y),
					image.Rect(q.Min.X, i.Min.Y, i.Min.X, i.Max.Y),
					image.Rect(i.Max.X, i.Min.Y, q.Max.X, i.Max.Y),
				} {
					if !s.Empty() {
						if len(next) == cap(next) {
							bounded = false
							break
						}
						next = append(next, s)
					}
				}
				if !bounded {
					break
				}
			}
			if !bounded {
				break
			}
			remaining, next = next, remaining[:0]
			if len(remaining) == 0 {
				break
			}
		}
		if !bounded {
			copyRegion(r)
			continue
		}
		for _, q := range remaining {
			copyRegion(q)
		}
	}
}
