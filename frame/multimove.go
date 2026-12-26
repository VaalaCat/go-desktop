package frame

import (
	"bytes"
	"image"
	"slices"
	"sort"

	"github.com/VaalaCat/go-desktop/internal/pixelmatch"
)

// PlanMultiTranslation detects up to four independent local integer motions
// from distributed samples and verifies every proposed tile byte-for-byte.
// It is a bounded fallback for a single-motion plan which misses large parts
// of mixed scroll/drag scenes. Returns no plan for unprofitable or fragmented
// changes. Existing CopyRegion consumers need no new wire format.
func PlanMultiTranslation(prev, cur PixelReader, hints []image.Rectangle, limit int) (damage []image.Rectangle, copies []CopyRegion, repairs []image.Rectangle, ok bool) {
	return planMultiTranslation(prev, cur, hints, limit, nil)
}

// PlanMultiTranslationFrom verifies the same bounded tile plan using motion
// vectors nominated by an earlier frame. The supplied vectors are only
// search candidates; all source pixels still have to match. A miss leaves
// the caller free to perform ordinary motion discovery.
func PlanMultiTranslationFrom(prev, cur PixelReader, hints []image.Rectangle, limit int, vectors []image.Point) (damage []image.Rectangle, copies []CopyRegion, repairs []image.Rectangle, ok bool) {
	if len(vectors) < 2 || len(vectors) > 4 {
		return nil, nil, nil, false
	}
	for i, v := range vectors {
		if v == (image.Point{}) || slices.Contains(vectors[:i], v) {
			return nil, nil, nil, false
		}
	}
	return planMultiTranslation(prev, cur, hints, limit, vectors)
}
func planMultiTranslation(prev, cur PixelReader, hints []image.Rectangle, limit int, offsets []image.Point) (damage []image.Rectangle, copies []CopyRegion, repairs []image.Rectangle, ok bool) {
	if prev == nil || cur == nil || prev.Bounds() != cur.Bounds() || limit < 2 {
		return nil, nil, nil, false
	}
	bounds := cur.Bounds()
	region := bounds
	if hints != nil {
		region = image.Rectangle{}
		for _, r := range hints {
			if r.Empty() || !r.In(bounds) {
				return nil, nil, nil, false
			}
			region = region.Union(r)
		}
	}
	if region.Dx() < 64 || region.Dy() < 32 || int64(region.Dx())*int64(region.Dy()) < 65536 {
		return nil, nil, nil, false
	}
	if offsets == nil {
		offsets = motionCandidates(prev, cur, region)
	}
	if len(offsets) < 2 {
		return nil, nil, nil, false
	}
	type cell struct {
		r    image.Rectangle
		mode uint8
	}
	type runKey struct {
		x0, x1 int
		mode   uint8
	}
	const tile = 32
	var cells []cell
	last := map[runKey]int{}
	match := newTranslationTileMatcher(prev, cur, tile)
	equal := match.equal
	var affected, moved int64
	var used [4]bool
	for y := region.Min.Y; y < region.Max.Y; y += tile {
		next := map[runKey]int{}
		var run cell
		flush := func() bool {
			if run.r.Empty() {
				return true
			}
			k := runKey{run.r.Min.X, run.r.Max.X, run.mode}
			if i, ok := last[k]; ok && cells[i].r.Max.Y == run.r.Min.Y {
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
			r := image.Rect(x, y, min(x+tile, region.Max.X), min(y+tile, region.Max.Y))
			if equal(r, image.Point{}) {
				if !flush() {
					return nil, nil, nil, false
				}
				continue
			}
			a := int64(r.Dx()) * int64(r.Dy())
			affected += a
			mode := uint8(0) // repair
			for i, off := range offsets {
				if equal(r, off) {
					mode = uint8(i + 1)
					moved += a
					used[i] = true
					break
				}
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
	vectors := 0
	for _, u := range used {
		if u {
			vectors++
		}
	}
	if vectors < 2 || moved < 8192 || moved*2 < affected {
		return nil, nil, nil, false
	}
	for _, c := range cells {
		damage = append(damage, c.r)
		if c.mode == 0 {
			repairs = append(repairs, c.r)
		} else {
			copies = append(copies, CopyRegion{c.r, c.r.Min.Add(offsets[c.mode-1])})
		}
	}
	return damage, copies, repairs, true
}

// Distribute a fixed number of non-flat needles across both axes. A single
// sample may vote at most once for a translation. Collisions only affect
// search cost; the rectangle pass above verifies actual pixels.
func motionCandidates(prev, cur PixelReader, region image.Rectangle) []image.Point {
	b := cur.Bounds()
	const sampleWidth = 16
	const radius = 64
	votes := make(map[image.Point]int)
	pair := newRowPair(cur, prev, sampleWidth+2*radius)
	for gy := 0; gy < 4; gy++ {
		for gx := 0; gx < 4; gx++ {
			x := region.Min.X + (2*gx+1)*(region.Dx()-sampleWidth)/8
			y := min(region.Max.Y-2, region.Min.Y+(2*gy+1)*region.Dy()/8)
			// Try two nearby transitions in each spatial cell. Prefer a
			// distinct strip; repeated flat runs provide ambiguous votes.
			for attempt := 0; attempt < 3; attempt++ {
				yy := min(region.Max.Y-2, y+attempt*7)
				needle := scratchRow(cur, yy, x, sampleWidth, pair.aScratch)
				if len(needle) != sampleWidth*4 || bytes.Equal(needle, scratchRow(prev, yy, x, sampleWidth, pair.bScratch)) {
					continue
				}
				distinct := false
				for j := 4; j < len(needle); j += 4 {
					if !bytes.Equal(needle[:4], needle[j:j+4]) {
						distinct = true
						break
					}
				}
				if !distinct {
					continue
				}
				// Snapshot the needle before using scratch for its second row.
				var first, second [sampleWidth * 4]byte
				copy(first[:], needle)
				copy(second[:], scratchRow(cur, yy+1, x, sampleWidth, pair.aScratch))
				left, right := max(b.Min.X, x-radius), min(b.Max.X, x+sampleWidth+radius)
				top, bottom := max(b.Min.Y, yy-radius), min(b.Max.Y-2, yy+radius)
				match := pixelmatch.New(first[:])
				for py := top; py <= bottom; py++ {
					hay := scratchRow(prev, py, left, right-left, pair.bScratch)
					start := 0
					// Store short list first because a scratch-backed row may
					// be invalidated by looking at its next scanline.
					var hits [3]int
					n := 0
					for n < len(hits) && start+len(first) <= len(hay) {
						j := match.Index(hay[start:])
						if j < 0 {
							break
						}
						j += start
						start = j + 4
						if j%4 == 0 {
							hits[n] = left + j/4
							n++
						}
					}
					for _, px := range hits[:n] {
						o := image.Pt(px-x, py-yy)
						if o == (image.Point{}) || !bytes.Equal(second[:], scratchRow(prev, py+1, px, sampleWidth, pair.bScratch)) {
							continue
						}
						if _, ok := votes[o]; ok || len(votes) < 1024 {
							votes[o]++
						}
					}
				}
				break
			}
		}
	}
	// Deterministic ties: support, displacement magnitude, coordinates.
	type candidate struct {
		off image.Point
		n   int
	}
	a := make([]candidate, 0, len(votes))
	for o, n := range votes {
		if n >= 2 {
			a = append(a, candidate{o, n})
		}
	}
	sort.Slice(a, func(i, j int) bool {
		if a[i].n != a[j].n {
			return a[i].n > a[j].n
		}
		x, y := a[i].off, a[j].off
		dx, dy := absInt(x.X)+absInt(x.Y), absInt(y.X)+absInt(y.Y)
		if dx != dy {
			return dx < dy
		}
		if x.Y != y.Y {
			return x.Y < y.Y
		}
		return x.X < y.X
	})
	out := make([]image.Point, 0, min(4, len(a)))
	for _, c := range a[:min(4, len(a))] {
		out = append(out, c.off)
	}
	return out
}
