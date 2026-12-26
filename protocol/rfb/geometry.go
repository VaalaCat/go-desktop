package rfb

import (
	"encoding/binary"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/rectplan"
)

// planGeometry materializes a small countable partition only for large,
// substantially flat updates. No LastRect pseudo-encoding is required.
// Copies and cursor records have already reserved their rectangle budget.
func planGeometry(src frame.PixelReader, rects []image.Rectangle, limit int, zrle, tight bool) []rectplan.Rect {
	var out []rectplan.Rect
	if (!tight && !zrle) || limit < len(rects) {
		return nil
	}
	var row rectplan.Row
	var scratch [2][]byte
	if reader, ok := src.(frame.ScratchPixelReader); ok {
		row = func(y, x, w, lane int) []byte {
			if len(scratch[lane]) < w*4 {
				scratch[lane] = make([]byte, src.Bounds().Dx()*4)
			}
			return reader.RowWithScratch(y, x, w, scratch[lane][:w*4])
		}
	} else {
		row = func(y, x, w, _ int) []byte { return src.Row(y, x, w) }
	}
	for i, r := range rects {
		const minArea, minCoverage = 8192, 25
		remaining := limit - len(out) - (len(rects) - i - 1)
		if out == nil {
			remaining -= i
		}
		// No mixed-region search for tiny repairs; broad solid exposed
		// scroll strips may still use a single byte-proven fill.
		if r.Dx()*r.Dy() < minArea {
			if out != nil {
				out = append(out, rectplan.Rect{Bounds: r})
			}
			continue
		}
		partitionLimit := min(remaining, 16)
		coverage := minCoverage
		if !tight {
			// For strict ZRLE most mixed layouts already compress well at
			// tile level. Only search for a highly uniform backdrop with
			// small embedded content; even then require a substantial
			// reduction in pixels that would share a mixed 64x64 tile.
			coverage = 85
			partitionLimit = min(partitionLimit, 8)
			if !almostSolidBackdrop(row, r) {
				partitionLimit = min(partitionLimit, 1)
			}
		}
		parts := rectplan.Partition(row, r, minArea, coverage, partitionLimit)
		if !tight && len(parts) > 1 && !zrlePartitionWorth(row, r, parts) {
			parts = nil
		}
		if len(parts) == 0 {
			if out != nil {
				out = append(out, rectplan.Rect{Bounds: r})
			}
			continue
		}
		if out == nil {
			if len(rects) == 1 {
				return parts
			}
			out = make([]rectplan.Rect, 0, len(rects)+len(parts)-1)
			for _, prev := range rects[:i] {
				out = append(out, rectplan.Rect{Bounds: prev})
			}
		}
		out = append(out, parts...)
	}
	return out
}

func nativePixelBytes(pixel uint32) (v [4]byte) {
	binary.LittleEndian.PutUint32(v[:], pixel)
	return v
}

// A probe is only permission to search; final geometry is always proven.
func almostSolidBackdrop(row rectplan.Row, r image.Rectangle) bool {
	if r.Dx() < 128 || r.Dy() < 128 || r.Dx()*r.Dy() < 65536 {
		return false
	}
	c := binary.LittleEndian.Uint32(row(r.Min.Y, r.Min.X, 1, 0))
	if binary.LittleEndian.Uint32(row(r.Min.Y, r.Max.X-1, 1, 0)) != c ||
		binary.LittleEndian.Uint32(row(r.Max.Y-1, r.Min.X, 1, 0)) != c ||
		binary.LittleEndian.Uint32(row(r.Max.Y-1, r.Max.X-1, 1, 0)) != c {
		return false
	}
	matches := 0
	for yi := 0; yi < 4; yi++ {
		y := r.Min.Y + (2*yi+1)*r.Dy()/8
		for xi := 0; xi < 4; xi++ {
			x := r.Min.X + (2*xi+1)*r.Dx()/8
			a := row(y, x, 4, 0)
			if binary.LittleEndian.Uint32(a) == c && binary.LittleEndian.Uint32(a[12:]) == c {
				matches++
			}
		}
	}
	return matches >= 13
}

// In the strict ZRLE lane geometry is only a win if it keeps flat pixels
// out of mixed tiles. All-solid regions are handled separately, and the
// ordered compression stream is unchanged.
func zrlePartitionWorth(row rectplan.Row, r image.Rectangle, parts []rectplan.Rect) bool {
	var mixed []image.Rectangle
	var newArea, oldArea int
	for _, p := range parts {
		n := p.Bounds.Dx() * p.Bounds.Dy()
		if n < 256 {
			return false
		} // do not introduce Raw fallback
		if !p.Solid {
			mixed = append(mixed, p.Bounds)
			newArea += n
		}
	}
	if newArea == 0 || newArea*20 > r.Dx()*r.Dy()*3 {
		return false
	}
	// Palette-coded UI tiles are already small even when mixed with a
	// flat color. Restrict this optimization to regions with sampled
	// high color diversity, where raw mixed tiles otherwise carry a
	// substantial flat border. The proof remains the partition itself.
	rich := false
	for _, m := range mixed {
		if m.Dx()*m.Dy() < 4096 {
			continue
		}
		var seen [64]uint32
		n := 0
		for yi := 0; yi < 8; yi++ {
			y := m.Min.Y + (2*yi+1)*m.Dy()/16
			for xi := 0; xi < 8; xi++ {
				x := m.Min.X + (2*xi+1)*m.Dx()/16
				c := binary.LittleEndian.Uint32(row(y, x, 1, 0)) & 0xffffff
				found := false
				for j := 0; j < n; j++ {
					if seen[j] == c {
						found = true
						break
					}
				}
				if !found {
					seen[n] = c
					n++
				}
			}
		}
		if n >= 16 {
			rich = true
			break
		}
	}
	if !rich {
		return false
	}
	for y := r.Min.Y; y < r.Max.Y; y += 64 {
		for x := r.Min.X; x < r.Max.X; x += 64 {
			t := image.Rect(x, y, min(x+64, r.Max.X), min(y+64, r.Max.Y))
			for _, m := range mixed {
				if t.Overlaps(m) {
					oldArea += t.Dx() * t.Dy()
					break
				}
			}
		}
	}
	return oldArea-newArea >= 8192 && oldArea >= newArea+newArea/4
}
