package frame

import (
	"bytes"
	"image"

	"github.com/VaalaCat/go-desktop/internal/pixelmatch"
)

// PlanCoarseTranslation detects bounded horizontal/diagonal movement, or a
// viewport scroll with unchanged borders. Candidate matches are hints only;
// every emitted copy is verified against immutable baseline pixels. Regions
// are disjoint; all affected pixels that cannot be copied are repaired.
// Input hints, when present, follow the conservative DamageSince contract.
func PlanCoarseTranslation(prev, cur PixelReader, hints []image.Rectangle, limit int) (damage []image.Rectangle, copies []CopyRegion, repairs []image.Rectangle, ok bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() || limit < 2 {
		return
	}
	bounds := cur.Bounds()
	region := bounds
	if hints != nil {
		region = image.Rectangle{}
		for _, r := range hints {
			if r.Empty() || !r.In(bounds) {
				region = bounds
				break
			}
			region = region.Union(r)
		}
	}
	if region.Dx()*region.Dy() < 64*1024 || region.Dx() < 32 || region.Dy() < 16 {
		return
	}
	off, found := translationOffset(prev, cur, region)
	if !found {
		return
	}
	// An opaque window moved inside the exact damage envelope is often a
	// single rectangle: its old and new bounds form the union. Verify the
	// whole proposed translated overlap before resorting to the tile grid.
	if d, c, r, ok := PlanEnvelopeTranslation(prev, cur, region, off, limit); ok {
		return d, c, r, true
	}
	return planTranslationOffset(prev, cur, region, off, limit)
}

// PlanTranslationFrom attempts the same exact tile/refinement policy for
// a previously nominated vector without searching for another offset.
// A failed or unprofitable proof returns no plan. It never trusts a stale
// motion hint as evidence of equality.
func PlanTranslationFrom(prev, cur PixelReader, region image.Rectangle, off image.Point, limit int) ([]image.Rectangle, []CopyRegion, []image.Rectangle, bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() || region.Empty() || !region.In(cur.Bounds()) || limit < 2 || off == (image.Point{}) {
		return nil, nil, nil, false
	}
	bounds := cur.Bounds()
	if off.X <= -bounds.Dx() || off.X >= bounds.Dx() || off.Y <= -bounds.Dy() || off.Y >= bounds.Dy() || !region.Add(off).Overlaps(bounds) || int64(region.Dx())*int64(region.Dy()) < 64*1024 {
		return nil, nil, nil, false
	}
	if d, c, r, ok := PlanEnvelopeTranslation(prev, cur, region, off, limit); ok {
		return d, c, r, true
	}
	return planTranslationOffset(prev, cur, region, off, limit)
}

// PlanEnvelopeTranslation verifies a proposed motion vector against every
// pixel in the overlapping part of a valid conservative damage envelope.
// The remainder is repaired exactly. A hint is never treated as proof.
func PlanEnvelopeTranslation(prev, cur PixelReader, region image.Rectangle, off image.Point, limit int) ([]image.Rectangle, []CopyRegion, []image.Rectangle, bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() || region.Empty() || !region.In(cur.Bounds()) || limit < 5 || off == (image.Point{}) || off.X <= -region.Dx() || off.X >= region.Dx() || off.Y <= -region.Dy() || off.Y >= region.Dy() {
		return nil, nil, nil, false
	}
	inside := region.Intersect(region.Sub(off))
	area := int64(region.Dx()) * int64(region.Dy())
	matched := int64(inside.Dx()) * int64(inside.Dy())
	// Only use when the proposed moved rectangle is overwhelmingly the
	// envelope. Broad/irregular damage gets the normal sparse tile plan.
	if inside.Empty() || matched < 64*1024 || matched*8 < area*7 {
		return nil, nil, nil, false
	}
	pair := newRowPair(cur, prev, inside.Dx())
	equal := func(y int) bool {
		a := scratchRow(cur, y, inside.Min.X, inside.Dx(), pair.aScratch)
		b := scratchRow(prev, y+off.Y, inside.Min.X+off.X, inside.Dx(), pair.bScratch)
		return len(a) == inside.Dx()*4 && len(b) == len(a) && bytes.Equal(a, b)
	}
	// Cheap rejection before the full proof.
	if !equal(inside.Min.Y) || !equal(inside.Max.Y-1) || !equal(inside.Min.Y+inside.Dy()/2) {
		return nil, nil, nil, false
	}
	for y := inside.Min.Y + 1; y < inside.Max.Y-1; y++ {
		if !equal(y) {
			return nil, nil, nil, false
		}
	}
	var repair []image.Rectangle
	for _, r := range []image.Rectangle{
		image.Rect(region.Min.X, region.Min.Y, region.Max.X, inside.Min.Y),
		image.Rect(region.Min.X, inside.Max.Y, region.Max.X, region.Max.Y),
		image.Rect(region.Min.X, inside.Min.Y, inside.Min.X, inside.Max.Y),
		image.Rect(inside.Max.X, inside.Min.Y, region.Max.X, inside.Max.Y),
	} {
		if !r.Empty() {
			repair = append(repair, r)
		}
	}
	return []image.Rectangle{region}, []CopyRegion{{Destination: inside, Source: inside.Min.Add(off)}}, repair, true
}

func planTranslationOffset(prev, cur PixelReader, region image.Rectangle, off image.Point, limit int) (damage []image.Rectangle, copies []CopyRegion, repairs []image.Rectangle, ok bool) {
	// Match tiles against original or translated pixels, then merge only
	// compatible adjacent tiles. The grid is a heuristic, not wire state.
	// 32x32 tiles keep newly-exposed bands sufficiently narrow.
	const tile = 32
	type cell struct {
		r    image.Rectangle
		mode uint8
	}
	type key struct {
		x0, x1 int
		mode   uint8
	}
	var cells []cell
	last := map[key]int{}
	match := newTranslationTileMatcher(prev, cur, tile)
	equal := match.equal
	var moved, affected int64
	for y := region.Min.Y; y < region.Max.Y; y += tile {
		next := map[key]int{}
		var run cell
		flush := func() bool {
			if run.r.Empty() {
				return true
			}
			k := key{run.r.Min.X, run.r.Max.X, run.mode}
			if i, yes := last[k]; yes && cells[i].r.Max.Y == run.r.Min.Y {
				cells[i].r.Max.Y = run.r.Max.Y
				next[k] = i
			} else {
				if len(cells) >= limit {
					return false
				}
				next[k] = len(cells)
				cells = append(cells, run)
			}
			run = cell{}
			return true
		}
		for x := region.Min.X; x < region.Max.X; x += tile {
			r := image.Rect(x, y, min(region.Max.X, x+tile), min(region.Max.Y, y+tile))
			if equal(r, image.Point{}) {
				if !flush() {
					return nil, nil, nil, false
				}
				continue
			}
			mode := uint8(2)
			area := int64(r.Dx()) * int64(r.Dy())
			affected += area
			if equal(r, off) {
				mode = 1
				moved += area
			}
			if run.mode == mode && !run.r.Empty() && run.r.Max.X == r.Min.X {
				run.r.Max.X = r.Max.X
			} else {
				if !flush() {
					return nil, nil, nil, false
				}
				run = cell{r, mode}
			}
		}
		if !flush() {
			return nil, nil, nil, false
		}
		last = next
	}
	// Reject sparse coincidental translations. Wire copy of a few flat tiles
	// is not worth the extra work; at least 1/3 changed tile coverage.
	if moved < 8192 || moved*3 < affected {
		return nil, nil, nil, false
	}
	extra := limit - len(cells)
	for _, v := range cells {
		damage = append(damage, v.r)
		if v.mode == 1 {
			copies = append(copies, CopyRegion{v.r, v.r.Min.Add(off)})
		} else {
			// Coarse tiles deliberately trade geometry for speed. Thin
			// mixed boundary strips can contain mostly exact translated
			// pixels (e.g. a window moved three rows or eleven columns).
			// Carve one verified interior before encoding the repair.
			if extra > 0 {
				if m, sides, ok := carveTranslationRepair(prev, cur, v.r, off); ok && len(sides) <= extra {
					copies = append(copies, m)
					repairs = append(repairs, sides...)
					extra -= len(sides)
					continue
				}
			}
			repairs = append(repairs, v.r)
		}
	}
	return damage, copies, repairs, true
}

// translationOffset uses short, nonuniform changed strips as an inexpensive
// binary search needle over a small previous-frame neighborhood. Votes are
// bounded and ties deterministic. A match on a sample never authorizes copy.
func translationOffset(prev, cur PixelReader, region image.Rectangle) (image.Point, bool) {
	bounds := cur.Bounds()
	const width = 24
	const radiusX = 64
	const radiusY = 48
	const maxSamples = 20
	var samples int
	score := make(map[image.Point]int)
	var best image.Point
	bestN := 0
	scratch := make([]byte, (width+2*radiusX)*4)
	// Cover both halves first; offsets are sometimes reported on tiled or
	// partially changed windows. Nonuniform runs avoid repeated flat pixels.
	for phase := 0; phase < 2 && samples < maxSamples; phase++ {
		for y := region.Min.Y + 6 + phase*9; y+2 < region.Max.Y && samples < maxSamples; y += max(19, region.Dy()/29) {
			for x := region.Min.X + 3 + phase*17; x+width <= region.Max.X && samples < maxSamples; x += max(31, region.Dx()/21) {
				needle := cur.Row(y, x, width)
				if len(needle) != width*4 || bytes.Equal(needle, prev.Row(y, x, width)) {
					continue
				}
				distinct := false
				for i := 4; i < len(needle); i += 4 {
					if !bytes.Equal(needle[:4], needle[i:i+4]) {
						distinct = true
						break
					}
				}
				if !distinct {
					continue
				}
				samples++
				// Once a sample nominates a plausible offset, score it
				// directly on the next independent anchor before paying
				// for another neighborhood scan. A wrong nomination
				// falls through to the bounded search below.
				if bestN > 0 && x+best.X >= bounds.Min.X && x+best.X+width <= bounds.Max.X && y+best.Y >= bounds.Min.Y && y+best.Y+1 < bounds.Max.Y &&
					bytes.Equal(needle, prev.Row(y+best.Y, x+best.X, width)) &&
					bytes.Equal(cur.Row(y+1, x, width), prev.Row(y+best.Y+1, x+best.X, width)) {
					score[best]++
					bestN++
					if bestN >= 5 {
						return best, true
					}
					continue
				}
				left, right := max(bounds.Min.X, x-radiusX), min(bounds.Max.X, x+radiusX+width)
				top, bottom := max(bounds.Min.Y, y-radiusY), min(bounds.Max.Y-2, y+radiusY)
				if right-left < width {
					continue
				}
				match := pixelmatch.New(needle)
				for py := top; py <= bottom; py++ {
					hay := scratchRow(prev, py, left, right-left, scratch)
					// Avoid an unbounded repeated-pattern loop. Sampling is heuristic.
					start := 0
					for matches := 0; matches < 3 && start+len(needle) <= len(hay); matches++ {
						j := match.Index(hay[start:])
						if j < 0 {
							break
						}
						j += start
						start = j + 4
						if j%4 != 0 {
							continue
						}
						px := left + j/4
						o := image.Pt(px-x, py-y)
						if o == (image.Point{}) {
							continue
						}
						if !bytes.Equal(cur.Row(y+1, x, width), prev.Row(py+1, px, width)) {
							continue
						}
						if _, exists := score[o]; !exists && len(score) >= 1024 {
							continue
						}
						score[o]++
						n := score[o]
						if n > bestN || n == bestN && (absInt(o.X)+absInt(o.Y) < absInt(best.X)+absInt(best.Y) || absInt(o.X)+absInt(o.Y) == absInt(best.X)+absInt(best.Y) && (o.Y < best.Y || o.Y == best.Y && o.X < best.X)) {
							best, bestN = o, n
						}
					}
				}
				if bestN >= 5 {
					return best, true
				}
			}
		}
	}
	return best, bestN >= 3
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// carveTranslationRepair trims a single verified translated rectangle out
// of a thin coarse mixed tile row or column. Every selected row contributes
// to the exact intersection, not just probes. Only one carve is produced,
// so the caller can enforce a strict wire-rectangle budget.
func carveTranslationRepair(prev, cur PixelReader, r image.Rectangle, off image.Point) (CopyRegion, []image.Rectangle, bool) {
	fail := func() (CopyRegion, []image.Rectangle, bool) { return CopyRegion{}, nil, false }
	area := int64(r.Dx()) * int64(r.Dy())
	if off == (image.Point{}) || area < 1024 || area > 128*1024 || (r.Dx() > 64 && r.Dy() > 64) || max(r.Dx(), r.Dy()) < 2*min(r.Dx(), r.Dy()) {
		return fail()
	}
	inside := r.Intersect(cur.Bounds().Sub(off))
	if inside.Dx() < 8 || inside.Dy() < 2 {
		return fail()
	}
	w := inside.Dx()
	p := newRowPair(cur, prev, w)
	// A small central seed is sufficient to find the contiguous match.
	// Thin vertical edges often uncover the side opposite motion; bias
	// toward the other half to avoid testing an exposed border.
	seedW := min(w, max(8, w/4))
	seedL := (w - seedW) / 2
	if w <= 64 {
		if off.X < 0 {
			seedL = w - seedW
		} else if off.X > 0 {
			seedL = 0
		}
	}
	seedR := seedL + seedW
	var best, run image.Rectangle
	bestArea := int64(0)
	for y := inside.Min.Y; y < inside.Max.Y; y++ {
		a := scratchRow(cur, y, inside.Min.X, w, p.aScratch)
		b := scratchRow(prev, y+off.Y, inside.Min.X+off.X, w, p.bScratch)
		if len(a) != w*4 || len(b) != w*4 || !bytes.Equal(a[seedL*4:seedR*4], b[seedL*4:seedR*4]) {
			run = image.Rectangle{}
			continue
		}
		lo, hi := 0, seedL
		for lo < hi {
			mid := (lo + hi) / 2
			if bytes.Equal(a[mid*4:seedL*4], b[mid*4:seedL*4]) {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		left := lo
		lo, hi = seedR, w
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if bytes.Equal(a[seedR*4:mid*4], b[seedR*4:mid*4]) {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		right := lo
		line := image.Rect(inside.Min.X+left, y, inside.Min.X+right, y+1)
		if run.Empty() {
			run = line
		} else {
			// Preserve a candidate before a sharp current-row width
			// reduction; starting a new run can find a larger interior.
			x0, x1 := max(run.Min.X, line.Min.X), min(run.Max.X, line.Max.X)
			if x1-x0 < run.Dx()/2 {
				run = line
			} else {
				run.Min.X, run.Max.X, run.Max.Y = x0, x1, y+1
			}
		}
		n := int64(run.Dx()) * int64(run.Dy())
		if n > bestArea {
			best, bestArea = run, n
		}
	}
	if bestArea < 1024 || bestArea*3 < area || best == r {
		return fail()
	}
	var sides []image.Rectangle
	for _, q := range []image.Rectangle{
		image.Rect(r.Min.X, r.Min.Y, r.Max.X, best.Min.Y),
		image.Rect(r.Min.X, best.Max.Y, r.Max.X, r.Max.Y),
		image.Rect(r.Min.X, best.Min.Y, best.Min.X, best.Max.Y),
		image.Rect(best.Max.X, best.Min.Y, r.Max.X, best.Max.Y),
	} {
		if !q.Empty() {
			sides = append(sides, q)
		}
	}
	return CopyRegion{best, best.Min.Add(off)}, sides, true
}

// PlanLongTranslation is a rare fallback after local movement detection
// and exact damage refinement have failed on a broadly localized update.
// It searches arbitrary integer translations using bounded changed
// non-flat needles, then verifies the proposed coarse copy plan exactly.
// Callers should not use this expensive search for ordinary dense updates.
func PlanLongTranslation(prev, cur PixelReader, region image.Rectangle, limit int) ([]image.Rectangle, []CopyRegion, []image.Rectangle, bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() || region.Empty() || !region.In(cur.Bounds()) || limit < 2 || region.Dx() < 128 || region.Dy() < 64 || int64(region.Dx())*int64(region.Dy()) < 256*1024 {
		return nil, nil, nil, false
	}
	off, ok := longTranslationOffset(prev, cur, region)
	if !ok {
		return nil, nil, nil, false
	}
	return planTranslationOffset(prev, cur, region, off, limit)
}

func longTranslationOffset(prev, cur PixelReader, region image.Rectangle) (image.Point, bool) {
	const width = 24
	b := cur.Bounds()
	pair := newRowPair(cur, prev, b.Dx())
	type sample struct {
		x, y int
		a, z [width * 4]byte
	}
	var samples [16]sample
	count := 0
	for gy := 0; gy < 4; gy++ {
		for gx := 0; gx < 4; gx++ {
			x := region.Min.X + (2*gx+1)*(region.Dx()-width)/8
			y := min(region.Max.Y-2, region.Min.Y+(2*gy+1)*region.Dy()/8)
			for j := 0; j < 8; j++ {
				yy := min(region.Max.Y-2, y+j*3)
				xx := min(region.Max.X-width, x+(j%3)*7)
				needle := scratchRow(cur, yy, xx, width, pair.aScratch)
				if len(needle) != width*4 || bytes.Equal(needle, scratchRow(prev, yy, xx, width, pair.bScratch)) {
					continue
				}
				distinct := false
				for i := 4; i < len(needle); i += 4 {
					if !bytes.Equal(needle[:4], needle[i:i+4]) {
						distinct = true
						break
					}
				}
				if !distinct {
					continue
				}
				v := &samples[count]
				v.x, v.y = xx, yy
				copy(v.a[:], needle)
				copy(v.z[:], scratchRow(cur, yy+1, xx, width, pair.aScratch))
				count++
				break
			}
		}
	}
	if count < 2 {
		return image.Point{}, false
	}
	// Try wide horizontal jumps with small vertical offset first. A
	// verified nomination is scored directly on subsequent needles;
	// only a miss scans additional rows. An arbitrary two-axis jump
	// still gets the bounded full-frame fallback.
	for phase := 0; phase < 2; phase++ {
		votes := make(map[image.Point]int)
		var best image.Point
		bestN := 0
		for _, v := range samples[:count] {
			x, y := v.x, v.y
			if bestN > 0 && x+best.X >= b.Min.X && x+best.X+width <= b.Max.X && y+best.Y >= b.Min.Y && y+best.Y+1 < b.Max.Y &&
				bytes.Equal(v.a[:], scratchRow(prev, y+best.Y, x+best.X, width, pair.bScratch)) &&
				bytes.Equal(v.z[:], scratchRow(prev, y+best.Y+1, x+best.X, width, pair.bScratch)) {
				bestN++
				votes[best] = bestN
				if bestN >= 3 {
					return best, true
				}
				continue
			}
			top, bottom := b.Min.Y, b.Max.Y-2
			if phase == 0 {
				top, bottom = max(top, y-64), min(bottom, y+64)
			}
			match := pixelmatch.New(v.a[:])
			for py := top; py <= bottom; py++ {
				hay := scratchRow(prev, py, b.Min.X, b.Dx(), pair.bScratch)
				start := 0
				var hits [3]int
				n := 0
				for n < len(hits) && start+len(v.a) <= len(hay) {
					k := match.Index(hay[start:])
					if k < 0 {
						break
					}
					k += start
					start = k + 4
					if k%4 == 0 {
						hits[n] = b.Min.X + k/4
						n++
					}
				}
				for _, px := range hits[:n] {
					o := image.Pt(px-x, py-y)
					if absInt(o.X) <= 64 && absInt(o.Y) <= 48 {
						continue
					}
					if !bytes.Equal(v.z[:], scratchRow(prev, py+1, px, width, pair.bScratch)) {
						continue
					}
					if _, exists := votes[o]; !exists && len(votes) >= 1024 {
						continue
					}
					votes[o]++
					n := votes[o]
					if n > bestN || n == bestN && (o.Y < best.Y || o.Y == best.Y && o.X < best.X) {
						best, bestN = o, n
					}
				}
			}
			if bestN >= 3 {
				return best, true
			}
		}
		if bestN >= 2 {
			return best, true
		}
	}
	return image.Point{}, false
}

// PlanPredictedWindowMove uses the preceding verified copy as a search hint
// for an opaque window continuing along the same vector. Every copied byte
// and all pixels outside the predicted damage envelope are verified; a
// mismatch falls back to ordinary planning. The newly uncovered strips are
// exact repairs. No previous image is retained by the planner itself.
func PlanPredictedWindowMove(prev, cur PixelReader, prior CopyRegion, limit int) (damage []image.Rectangle, copies []CopyRegion, repairs []image.Rectangle, ok bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() || limit < 5 {
		return
	}
	b := cur.Bounds()
	r := prior.Destination
	off := prior.Source.Sub(r.Min)
	if r.Empty() || !r.In(b) || off.X == 0 || off.X <= -b.Dx() || off.X >= b.Dx() || off.Y <= -b.Dy() || off.Y >= b.Dy() {
		return
	}
	dest := r.Sub(off)
	envelope := r.Union(dest)
	if !dest.In(b) || int64(r.Dx())*int64(r.Dy()) < 64*1024 || envelope.Dx()*4 >= b.Dx()*3 || envelope.Dy()*5 >= b.Dy()*4 {
		return
	}
	pair := newRowPair(cur, prev, b.Dx())
	shared, _ := cur.(SharedPixelReader)
	compare := func(q image.Rectangle, o image.Point) bool {
		if q.Empty() {
			return true
		}
		if o == (image.Point{}) && shared != nil && shared.SharesRegion(prev, q) {
			return true
		}
		// A tight full-width band can be compared in one bulk read.
		a, ac := cur.(*Buffer)
		z, zc := prev.(*Buffer)
		if ac && zc && q.Min.X == 0 && q.Dx() == b.Dx() && o.X == 0 && a.Stride == b.Dx()*4 && z.Stride == a.Stride && q.Add(o).In(b) {
			return bytes.Equal(a.Pix[q.Min.Y*a.Stride:q.Max.Y*a.Stride], z.Pix[(q.Min.Y+o.Y)*z.Stride:(q.Max.Y+o.Y)*z.Stride])
		}
		for y := q.Min.Y; y < q.Max.Y; y++ {
			a := scratchRow(cur, y, q.Min.X, q.Dx(), pair.aScratch)
			z := scratchRow(prev, y+o.Y, q.Min.X+o.X, q.Dx(), pair.bScratch)
			if len(a) != q.Dx()*4 || len(z) != len(a) || !bytes.Equal(a, z) {
				return false
			}
		}
		return true
	}
	if !compare(dest, off) {
		return
	}
	for _, q := range []image.Rectangle{image.Rect(b.Min.X, b.Min.Y, b.Max.X, envelope.Min.Y), image.Rect(b.Min.X, envelope.Max.Y, b.Max.X, b.Max.Y), image.Rect(b.Min.X, envelope.Min.Y, envelope.Min.X, envelope.Max.Y), image.Rect(envelope.Max.X, envelope.Min.Y, b.Max.X, envelope.Max.Y)} {
		if !compare(q, image.Point{}) {
			return nil, nil, nil, false
		}
	}
	for _, q := range []image.Rectangle{image.Rect(envelope.Min.X, envelope.Min.Y, envelope.Max.X, dest.Min.Y), image.Rect(envelope.Min.X, dest.Max.Y, envelope.Max.X, envelope.Max.Y), image.Rect(envelope.Min.X, dest.Min.Y, dest.Min.X, dest.Max.Y), image.Rect(dest.Max.X, dest.Min.Y, envelope.Max.X, dest.Max.Y)} {
		if !q.Empty() {
			repairs = append(repairs, q)
		}
	}
	return []image.Rectangle{envelope}, []CopyRegion{{Destination: dest, Source: r.Min}}, repairs, true
}
