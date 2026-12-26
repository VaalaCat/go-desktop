package frame

import (
	"bytes"
	"image"
)

// DiffRects refines conservative damage against the exact immutable baseline.
// Both readers must already be validated.
// It returns nil when refinement would exceed limit or when baseline geometry
// differs; an empty non-nil list means equal pixels. Unknown hints (nil) scan
// the bounds. Valid hints restrict comparisons to their union bounding box.
// The results are disjoint, deterministic and contain all changed pixels;
// adjacent tiles with the same extents are merged.
func DiffRects(previous, current PixelReader, hints []image.Rectangle, limit int) []image.Rectangle {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || limit <= 0 {
		return nil
	}
	bounds := current.Bounds()
	region := bounds
	if hints != nil {
		region = image.Rectangle{}
		for _, h := range hints {
			if h.Empty() || !h.In(bounds) {
				region = bounds
				break
			}
			region = region.Union(h)
		}
	}
	// Disjoint sparse hints can be far apart (cursor/terminal/one video
	// rectangle). The previous union scan paid for every pixel between them.
	// Use independent scans only if every hint is valid/disjoint and saves
	// at least half of the union area; overlap/invalid metadata keeps the
	// original conservative path. Bound the pairwise check to 32 hints.
	if sparseDisjointHints(hints, bounds, region) {
		out := make([]image.Rectangle, 0, min(limit, len(hints)))
		for _, r := range hints {
			remaining := limit - len(out)
			if remaining <= 0 {
				return nil
			}
			part := DiffRects(previous, current, []image.Rectangle{r}, remaining)
			if part == nil {
				return nil
			}
			out = append(out, part...)
		}
		return out
	}
	// Fine tiles avoid merging tiny markers with nearby content and preserve
	// useful scroll boundaries. Coarser tiles were measured to regress the
	// mixed scroll workload; keep the exact 32px strategy.
	const tile = 32
	pair := newRowPair(previous, current, tile)
	wide := newRowPair(previous, current, region.Dx())
	// Fast immutable row probes. For unchanged text/editor rows, compare
	// a whole native BGRA span once instead of repeating the same scan for
	// each tile. Retain the exact row mask for tile refinement; never skip
	// a row merely because a sample or hash matched.
	var changedRows [tile]bool
	shared, _ := previous.(SharedPixelReader)
	a, ac := previous.(*Buffer)
	b, bc := current.(*Buffer)
	contiguous := ac && bc && region.Min.X == 0 && region.Max.X == bounds.Dx() && a.Stride == bounds.Dx()*4 && b.Stride == a.Stride
	out := make([]image.Rectangle, 0, min(limit, 16))
	type span struct{ x, w int }
	last := map[span]int{}
	for y := region.Min.Y; y < region.Max.Y; y += tile {
		next := map[span]int{}
		bottom := min(y+tile, region.Max.Y)
		if shared != nil && shared.SharesRegion(current, image.Rect(region.Min.X, y, region.Max.X, bottom)) ||
			contiguous && bytes.Equal(a.Pix[y*a.Stride:bottom*a.Stride], b.Pix[y*b.Stride:bottom*b.Stride]) {
			last = next
			continue
		}
		anyChange := false
		for yy := y; yy < bottom; yy++ {
			aa, bb := wide.rows(yy, yy, region.Min.X, region.Dx())
			changedRows[yy-y] = !bytes.Equal(aa, bb)
			anyChange = anyChange || changedRows[yy-y]
		}
		if !anyChange {
			last = next
			continue
		}
		var run image.Rectangle
		flush := func() bool {
			if run.Empty() {
				return true
			}
			key := span{run.Min.X, run.Dx()}
			if i, ok := last[key]; ok && out[i].Max.Y == run.Min.Y {
				out[i].Max.Y = run.Max.Y
				next[key] = i
			} else {
				if len(out) == limit {
					return false
				}
				next[key] = len(out)
				out = append(out, run)
			}
			run = image.Rectangle{}
			return true
		}
		for x := region.Min.X; x < region.Max.X; x += tile {
			right := min(x+tile, region.Max.X)
			tileRect := image.Rect(x, y, right, bottom)
			var r image.Rectangle
			if shared == nil || !shared.SharesRegion(current, tileRect) {
				r = changedTileRows(pair, tileRect, changedRows[:bottom-y])
			}
			if r.Empty() {
				if !flush() {
					return nil
				}
				continue
			}
			if !run.Empty() && run.Max.X == r.Min.X && run.Min.Y == r.Min.Y && run.Max.Y == r.Max.Y {
				run.Max.X = r.Max.X
			} else {
				if !flush() {
					return nil
				}
				run = r
			}
		}
		if !flush() {
			return nil
		}
		last = next
	}
	return out
}

func changedTile(pair rowPair, r image.Rectangle) image.Rectangle {
	return changedTileRows(pair, r, nil)
}
func changedTileRows(pair rowPair, r image.Rectangle, rows []bool) image.Rectangle {
	var changed image.Rectangle
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if rows != nil && !rows[y-r.Min.Y] {
			continue
		}
		old, now := pair.rows(y, y, r.Min.X, r.Dx())
		if bytes.Equal(old, now) {
			continue
		}
		l, rr := 0, r.Dx()
		for l < rr && bytes.Equal(old[l*4:l*4+4], now[l*4:l*4+4]) {
			l++
		}
		for rr > l && bytes.Equal(old[(rr-1)*4:rr*4], now[(rr-1)*4:rr*4]) {
			rr--
		}
		changed = changed.Union(image.Rect(r.Min.X+l, y, r.Min.X+rr, y+1))
	}
	return changed
}

func sparseDisjointHints(hints []image.Rectangle, bounds, region image.Rectangle) bool {
	if len(hints) <= 1 || len(hints) > 32 {
		return false
	}
	var area int64
	for i, r := range hints {
		if r.Empty() || !r.In(bounds) {
			return false
		}
		for _, q := range hints[:i] {
			if r.Overlaps(q) {
				return false
			}
		}
		area += int64(r.Dx()) * int64(r.Dy())
	}
	return area*2 < int64(region.Dx())*int64(region.Dy())
}
