package rfb

import (
	"bytes"
	"image"
	"sort"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
)

type copyOp struct {
	rect   image.Rectangle
	offset image.Point
}

// matchTranslated compares a destination's current pixels to a fully valid
// old baseline. All CopyRect decisions are verified byte for byte. The
// detection heuristic only affects compression effectiveness, never correctness.
func (b *baseline) matchTranslated(src frame.PixelReader, r image.Rectangle, offset image.Point) bool {
	if !r.Add(offset).In(b.pixels.Bounds()) {
		return false
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		if !bytes.Equal(src.Row(y, r.Min.X, r.Dx()), b.pixels.Row(y+offset.Y, r.Min.X+offset.X, r.Dx())) {
			return false
		}
	}
	return true
}

// findTranslation tests bounded axial translations (e.g. desktop scrolling).
// Sample at most four sufficiently large dirty rectangles and choose the shift
// matching the most sample pixels. No quadratic full-screen tile hash index.
func (b *baseline) findTranslation(src frame.PixelReader, dirty []image.Rectangle) image.Point {
	if !b.allValid || len(dirty) < 4 {
		return image.Point{}
	}
	var samples [4]image.Rectangle
	var sampleRows [4][]byte
	var sampleMids [4]int
	var count int
	// Spread samples across dirty scene; use large tiles only.
	step := max(1, len(dirty)/4)
	for i := 0; i < len(dirty) && count < len(samples); i += step {
		r := dirty[i]
		if r.Dx()*r.Dy() >= 256 {
			samples[count] = r
			sampleMids[count] = r.Min.Y + r.Dy()/2
			sampleRows[count] = src.Row(sampleMids[count], r.Min.X, r.Dx())
			count++
		}
	}
	if count == 0 {
		return image.Point{}
	}
	bestScore := 0
	all := 0
	for _, r := range samples[:count] {
		all += r.Dx() * r.Dy()
	}
	var best image.Point
	scoreOffset := func(off image.Point) int {
		score := 0
		for j, r := range samples[:count] {
			if !r.Add(off).In(b.pixels.Bounds()) {
				continue
			}
			mid, row := sampleMids[j], sampleRows[j]
			x, y := r.Min.X+off.X, mid+off.Y
			if !bytes.Equal(row[:4], b.pixels.Row(y, x, 1)) || !bytes.Equal(row[len(row)-4:], b.pixels.Row(y, x+r.Dx()-1, 1)) {
				continue
			}
			if !bytes.Equal(row, b.pixels.Row(y, x, r.Dx())) {
				continue
			}
			if b.matchTranslated(src, r, off) {
				score += r.Dx() * r.Dy()
			}
		}
		return score
	}
	// Scroll tends to repeat its shift. Revalidate rather than blindly
	// trusting the preceding frame (or attempting 1024 candidates again).
	if b.lastOffset != (image.Point{}) {
		bestScore = scoreOffset(b.lastOffset)
		if bestScore > 0 {
			best = b.lastOffset
		}
		if bestScore*2 >= all {
			return best
		}
	}
	for n := 1; n <= 256; n++ {
		for _, off := range [4]image.Point{{Y: n}, {Y: -n}, {X: n}, {X: -n}} {
			if off == b.lastOffset {
				continue
			}
			score := scoreOffset(off)
			if score > bestScore {
				bestScore, best = score, off
			}
			if bestScore == all {
				b.lastOffset = best
				return best
			}
		}
	}
	b.lastOffset = best
	return best
}

// planCopies uses one global axial displacement. Copies precede all pixel
// writes, and are sorted opposite to destination movement so no copy consumes
// a source overwritten by a prior copy. Within-rectangle overlap is allowed
// by RFB CopyRect (client memmove semantics).
func (b *baseline) planCopies(src frame.PixelReader, dirty []image.Rectangle) (copies []copyOp, raw []image.Rectangle) {
	return b.planCopiesMode(src, dirty, false)
}
func (b *baseline) planCopiesMode(src frame.PixelReader, dirty []image.Rectangle, tightFill bool) (copies []copyOp, raw []image.Rectangle) {
	if tightFill && len(dirty) > 0 {
		// Standard Tight solid Fill costs at most a byte more than CopyRect,
		// with no translation search and no receiver-side overlapping copy.
		merged := coalesce(append([]image.Rectangle(nil), dirty...))
		if len(merged) <= 4 {
			solid := true
			for _, r := range merged {
				if _, ok := solidNative(src, r); !ok {
					solid = false
					break
				}
			}
			if solid {
				return nil, merged
			}
		}
	}
	off := b.findTranslation(src, dirty)
	if off == (image.Point{}) {
		return nil, coalesce(dirty)
	}
	var matching []image.Rectangle
	for _, r := range dirty {
		if r.Dx()*r.Dy() >= 64 && b.matchTranslated(src, r, off) {
			matching = append(matching, r)
		} else {
			raw = append(raw, r)
		}
	}
	// Extend across unchanged gaps if every pixel in the bounding move
	// really matches the old displaced source. This is crucial for striped
	// text scrolling where a tile-diff produces many separated strips.
	if len(matching) > 0 {
		var cover, extent image.Rectangle
		for _, r := range matching {
			cover = cover.Union(r)
		}
		for _, r := range dirty {
			extent = extent.Union(r)
		}
		if b.matchTranslated(src, cover, off) {
			cover = b.expandMove(src, cover, extent, off)
			matching = []image.Rectangle{cover}
			raw = nil
			for _, r := range dirty {
				raw = append(raw, subtractRect(r, cover)...)
			}
		}
	}
	matching = coalesce(matching)
	sort.Slice(matching, func(i, j int) bool {
		if off.Y > 0 {
			return matching[i].Min.Y < matching[j].Min.Y
		}
		if off.Y < 0 {
			return matching[i].Max.Y > matching[j].Max.Y
		}
		if off.X > 0 {
			return matching[i].Min.X < matching[j].Min.X
		}
		return matching[i].Max.X > matching[j].Max.X
	})
	for _, r := range matching {
		copies = append(copies, copyOp{r, off})
	}
	return copies, coalesce(raw)
}

// coalesce joins exact adjacent rectangles without adding unmodified pixels.
// Horizontal then vertical merge substantially reduces headers/flushes for
// continuous changed regions. The caller's rect slice may be reordered.
func coalesce(rects []image.Rectangle) []image.Rectangle {
	if len(rects) < 2 {
		return rects
	}
	sort.Slice(rects, func(i, j int) bool {
		a, b := rects[i], rects[j]
		if a.Min.Y != b.Min.Y {
			return a.Min.Y < b.Min.Y
		}
		if a.Max.Y != b.Max.Y {
			return a.Max.Y < b.Max.Y
		}
		return a.Min.X < b.Min.X
	})
	out := rects[:0]
	for _, r := range rects {
		n := len(out)
		if n > 0 && out[n-1].Min.Y == r.Min.Y && out[n-1].Max.Y == r.Max.Y && out[n-1].Max.X == r.Min.X {
			out[n-1].Max.X = r.Max.X
		} else {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Min.X != b.Min.X {
			return a.Min.X < b.Min.X
		}
		if a.Max.X != b.Max.X {
			return a.Max.X < b.Max.X
		}
		return a.Min.Y < b.Min.Y
	})
	joined := out[:0]
	for _, r := range out {
		n := len(joined)
		if n > 0 && joined[n-1].Min.X == r.Min.X && joined[n-1].Max.X == r.Max.X && joined[n-1].Max.Y == r.Min.Y {
			joined[n-1].Max.Y = r.Max.Y
		} else {
			joined = append(joined, r)
		}
	}
	return joined
}

// subtractRect partitions a rectangle around an already covered region.
func subtractRect(r, cover image.Rectangle) []image.Rectangle {
	i := r.Intersect(cover)
	if i.Empty() {
		return []image.Rectangle{r}
	}
	var out []image.Rectangle
	for _, p := range []image.Rectangle{image.Rect(r.Min.X, r.Min.Y, r.Max.X, i.Min.Y), image.Rect(r.Min.X, i.Max.Y, r.Max.X, r.Max.Y), image.Rect(r.Min.X, i.Min.Y, i.Min.X, i.Max.Y), image.Rect(i.Max.X, i.Min.Y, r.Max.X, i.Max.Y)} {
		if !p.Empty() {
			out = append(out, p)
		}
	}
	return out
}

// Expand only across verified contiguous rows/columns, bounded by the original
// request's dirty extent. This turns a tile ending inside a scroll's exposed
// stripe into one move plus one small raw/fill stripe instead of many strips.
func (b *baseline) expandMove(src frame.PixelReader, cover, extent image.Rectangle, off image.Point) image.Rectangle {
	extent = extent.Intersect(b.pixels.Bounds().Sub(off))
	if off.Y != 0 {
		// Widen first only when a whole side strip actually matches.
		left := image.Rect(extent.Min.X, cover.Min.Y, cover.Min.X, cover.Max.Y)
		right := image.Rect(cover.Max.X, cover.Min.Y, extent.Max.X, cover.Max.Y)
		if !left.Empty() && b.matchTranslated(src, left, off) {
			cover = cover.Union(left)
		}
		if !right.Empty() && b.matchTranslated(src, right, off) {
			cover = cover.Union(right)
		}
		for cover.Min.Y > extent.Min.Y {
			row := image.Rect(cover.Min.X, cover.Min.Y-1, cover.Max.X, cover.Min.Y)
			if !b.matchTranslated(src, row, off) {
				break
			}
			cover.Min.Y--
		}
		for cover.Max.Y < extent.Max.Y {
			row := image.Rect(cover.Min.X, cover.Max.Y, cover.Max.X, cover.Max.Y+1)
			if !b.matchTranslated(src, row, off) {
				break
			}
			cover.Max.Y++
		}
	} else {
		above := image.Rect(cover.Min.X, extent.Min.Y, cover.Max.X, cover.Min.Y)
		below := image.Rect(cover.Min.X, cover.Max.Y, cover.Max.X, extent.Max.Y)
		if !above.Empty() && b.matchTranslated(src, above, off) {
			cover = cover.Union(above)
		}
		if !below.Empty() && b.matchTranslated(src, below, off) {
			cover = cover.Union(below)
		}
		for cover.Min.X > extent.Min.X {
			col := image.Rect(cover.Min.X-1, cover.Min.Y, cover.Min.X, cover.Max.Y)
			if !b.matchTranslated(src, col, off) {
				break
			}
			cover.Min.X--
		}
		for cover.Max.X < extent.Max.X {
			col := image.Rect(cover.Max.X, cover.Min.Y, cover.Max.X+1, cover.Max.Y)
			if !b.matchTranslated(src, col, off) {
				break
			}
			cover.Max.X++
		}
	}
	return cover
}

// The peer's full exact baseline can reuse source-nominated motion without
// scanning candidate offsets. In-place CopyRect must preserve all reads.
func (b *baseline) planSourceMotion(src frame.PixelReader, request image.Rectangle, hints []image.Rectangle, limit int, vectors []image.Point) ([]copyOp, []image.Rectangle, bool) {
	if !b.allValid || request != src.Bounds() || len(vectors) == 0 {
		return nil, nil, false
	}
	d := lossless.PlanSourceMotion(b.pixels, src, hints, limit, vectors)
	if !d.Prepared || len(d.Copies) == 0 {
		return nil, nil, false
	}
	ordered := frame.OrderInPlaceCopies(d.Copies)
	if len(ordered) != len(d.Copies) {
		return nil, nil, false
	}
	copies := make([]copyOp, 0, len(ordered))
	for _, r := range ordered {
		copies = append(copies, copyOp{rect: r.Destination, offset: r.Source.Sub(r.Destination.Min)})
	}
	return copies, d.Repairs, true
}

// Try one large native-damage region as a move before the whole region goes
// through tile comparison. A native dirty hint is *not* a copy hint: choose
// a translation using bounded interior samples, then verify every destination
// byte against the immutable prior snapshot. Remaining hints are compared
// normally. Missing/incorrect guesses simply fall back to the regular planner.
func (b *baseline) planHintMove(src frame.PixelReader, request image.Rectangle, hints []image.Rectangle, tile, limit int) ([]copyOp, []image.Rectangle, bool) {
	if !b.allValid || limit < 2 {
		return nil, nil, false
	}
	if request == src.Bounds() {
		if move, repair, ok := frame.PlanWindowCopy(b.pixels, src, hints, limit); ok {
			return []copyOp{{rect: move.Destination, offset: move.Source.Sub(move.Destination.Min)}}, repair, true
		}
	}
	var large image.Rectangle
	for _, h := range hints {
		r := h.Intersect(request)
		if r.Dx()*r.Dy() > large.Dx()*large.Dy() {
			large = r
		}
	}
	if large.Dx() < 96 || large.Dy() < 96 || large.Dx()*large.Dy() < 64*1024 {
		return nil, nil, false
	}
	// The interior must contain actual changed pixels: skip broad but static
	// safety-reconciliation hints before searching shifts.
	samples := make([]image.Rectangle, 0, 4)
	changed := false
	for _, q := range [4]image.Point{{X: 1, Y: 1}, {X: 3, Y: 1}, {X: 1, Y: 3}, {X: 3, Y: 3}} {
		pt := large.Min.Add(image.Pt(large.Dx()*q.X/4, large.Dy()*q.Y/4))
		r := image.Rect(pt.X-16, pt.Y-16, pt.X+16, pt.Y+16)
		samples = append(samples, r)
		if !changed && !b.same(src, r) {
			changed = true
		}
	}
	if !changed {
		return nil, nil, false
	}
	off := b.findTranslation(src, samples)
	if off == (image.Point{}) {
		return nil, nil, false
	}
	move := large
	if off.Y > 0 {
		move.Max.Y -= off.Y
	} else if off.Y < 0 {
		move.Min.Y -= off.Y
	}
	if off.X > 0 {
		move.Max.X -= off.X
	} else if off.X < 0 {
		move.Min.X -= off.X
	}
	move = move.Intersect(b.pixels.Bounds().Sub(off))
	if move.Empty() || move.Dx()*move.Dy()*2 < large.Dx()*large.Dy() || !b.matchTranslated(src, move, off) {
		return nil, nil, false
	}
	move = b.expandMove(src, move, large, off)
	var remaining []image.Rectangle
	for _, h := range hints {
		remaining = append(remaining, subtractRect(h.Intersect(request), move)...)
	}
	raw := coalesce(b.dirtyHints(src, request, remaining, tile, limit-1))
	// dirtyHints can conservatively combine disjoint hints across the moved
	// region; trim against the verified copy to avoid an overlapping repair.
	var trimmed []image.Rectangle
	for _, r := range raw {
		trimmed = append(trimmed, subtractRect(r, move)...)
	}
	if len(trimmed)+1 > limit {
		return nil, nil, false
	}
	return []copyOp{{rect: move, offset: off}}, coalesce(trimmed), true
}
