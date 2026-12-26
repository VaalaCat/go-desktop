package rfb

import (
	"bytes"
	"encoding/binary"
	"image"
	"sort"

	"github.com/VaalaCat/go-desktop/frame"
)

type baseline struct {
	pixels     frame.PixelReader
	valid      []uint64
	allValid   bool
	borrowed   bool
	lastOffset image.Point
}

func newBaseline(w, h, max int) (*baseline, error) {
	b, e := frame.New(w, h, max)
	if e != nil {
		return nil, e
	}
	return &baseline{pixels: b, valid: make([]uint64, (w*h+63)/64)}, nil
}
func mask(n int) uint64 {
	if n == 64 {
		return ^uint64(0)
	}
	return (uint64(1) << n) - 1
}
func (b *baseline) validRange(start, n int) bool {
	for n > 0 {
		off := start % 64
		take := min(n, 64-off)
		m := mask(take) << off
		if b.valid[start/64]&m != m {
			return false
		}
		start += take
		n -= take
	}
	return true
}
func (b *baseline) markRange(start, n int) {
	for n > 0 {
		off := start % 64
		take := min(n, 64-off)
		b.valid[start/64] |= mask(take) << off
		start += take
		n -= take
	}
}
func (b *baseline) same(src frame.PixelReader, r image.Rectangle) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if (!b.allValid && !b.validRange(y*src.Bounds().Dx()+r.Min.X, r.Dx())) || !bytes.Equal(b.pixels.Row(y, r.Min.X, r.Dx()), src.Row(y, r.Min.X, r.Dx())) {
			return false
		}
	}
	return true
}

// A full-screen request leaves a baseline equal to an immutable source
// snapshot, so no per-viewer pixel copy is needed. Partial writes detach.
func (b *baseline) setFull(src frame.PixelReader) {
	b.pixels = src
	b.borrowed = true
	b.allValid = true
}
func (b *baseline) update(src frame.PixelReader, r image.Rectangle) {
	if r == src.Bounds() {
		b.setFull(src)
		return
	}
	if b.borrowed {
		b.pixels = frame.ClonePixels(b.pixels)
		b.borrowed = false
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(b.pixels.(*frame.Buffer).Row(y, r.Min.X, r.Dx()), src.Row(y, r.Min.X, r.Dx()))
		if !b.allValid {
			b.markRange(y*src.Bounds().Dx()+r.Min.X, r.Dx())
		}
	}
	if r == src.Bounds() {
		b.allValid = true
	}
}

// tiles are restricted to the requested rectangle. If the budget would be
// exceeded, send one raw rectangle rather than lose a required update.
func (b *baseline) dirty(src frame.PixelReader, r image.Rectangle, tile, limit int) []image.Rectangle {
	if b.allValid && r == src.Bounds() {
		old, oldOK := b.pixels.(*frame.Buffer)
		next, nextOK := src.(*frame.Buffer)
		if oldOK && nextOK && next.Stride == next.Width*4 && old.Stride == old.Width*4 && bytes.Equal(old.Pix[:old.Stride*old.Height], next.Pix[:next.Stride*next.Height]) {
			return nil
		}
	}
	var out []image.Rectangle
	for y := r.Min.Y; y < r.Max.Y; {
		yy := min((y/tile+1)*tile, r.Max.Y)
		for x := r.Min.X; x < r.Max.X; {
			xx := min((x/tile+1)*tile, r.Max.X)
			t := image.Rect(x, y, xx, yy)
			if changed := b.changedBounds(src, t); !changed.Empty() {
				out = append(out, changed)
				if len(out) > limit {
					return []image.Rectangle{r}
				}
			}
			x = xx
		}
		y = yy
	}
	return out
}

// changedBounds narrows a dirty tile to its actual changed pixel bounds. A
// tile containing any uninitialised pixels stays whole. Compare rows first,
// then only examine the edges of changed rows; dense motion avoids work once
// both horizontal extremes are known. The old baseline is never modified here.
func (b *baseline) changedBounds(src frame.PixelReader, r image.Rectangle) image.Rectangle {
	x0, y0, x1, y1 := r.Max.X, r.Max.Y, r.Min.X, r.Min.Y
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if !b.allValid && !b.validRange(y*src.Bounds().Dx()+r.Min.X, r.Dx()) {
			return r
		}
		old, now := b.pixels.Row(y, r.Min.X, r.Dx()), src.Row(y, r.Min.X, r.Dx())
		if bytes.Equal(old, now) {
			continue
		}
		y0 = min(y0, y)
		y1 = y + 1
		for x := r.Min.X; x < x0; x++ {
			i := (x - r.Min.X) * 4
			if binary.LittleEndian.Uint32(old[i:]) != binary.LittleEndian.Uint32(now[i:]) {
				x0 = x
				break
			}
		}
		for x := r.Max.X - 1; x >= x1; x-- {
			i := (x - r.Min.X) * 4
			if binary.LittleEndian.Uint32(old[i:]) != binary.LittleEndian.Uint32(now[i:]) {
				x1 = x + 1
				break
			}
		}
	}
	if x0 >= x1 || y0 >= y1 {
		return image.Rectangle{}
	}
	return image.Rect(x0, y0, x1, y1)
}

// dirtyHints avoids a large bounding-box scan for disjoint native damage.
// Tile fragments are unioned before comparing so overlapping hints cannot
// generate conflicting CopyRect operations. Dense hints retain the simple
// scan path; huge/adversarial tile maps are bounded by rectangle limits.
func (b *baseline) dirtyHints(src frame.PixelReader, request image.Rectangle, hints []image.Rectangle, tile, limit int) []image.Rectangle {
	var union image.Rectangle
	area := int64(0)
	for _, h := range hints {
		r := h.Intersect(request)
		if r.Empty() {
			continue
		}
		union = union.Union(r)
		area += int64(r.Dx()) * int64(r.Dy())
	}
	if union.Empty() {
		return nil
	}
	if len(hints) < 2 || area*2 >= int64(union.Dx())*int64(union.Dy()) {
		return b.dirty(src, union, tile, limit)
	}
	cells := make(map[image.Point]image.Rectangle)
	for _, h := range hints {
		r := h.Intersect(request)
		for y := r.Min.Y; y < r.Max.Y; {
			yy := min((y/tile+1)*tile, r.Max.Y)
			for x := r.Min.X; x < r.Max.X; {
				xx := min((x/tile+1)*tile, r.Max.X)
				k := image.Pt(x/tile, y/tile)
				cells[k] = cells[k].Union(image.Rect(x, y, xx, yy))
				if len(cells) > limit*2 {
					return b.dirty(src, union, tile, limit)
				}
				x = xx
			}
			y = yy
		}
	}
	out := make([]image.Rectangle, 0, min(len(cells), limit))
	for _, r := range cells {
		if ch := b.changedBounds(src, r); !ch.Empty() {
			out = append(out, ch)
			if len(out) > limit {
				return []image.Rectangle{union}
			}
		}
	}
	// Order matters only for deterministic candidate sampling.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Min.Y != out[j].Min.Y {
			return out[i].Min.Y < out[j].Min.Y
		}
		return out[i].Min.X < out[j].Min.X
	})
	return out
}
