package frame

import (
	"bytes"
	"image"
	"sort"

	"github.com/VaalaCat/go-desktop/internal/pixelmatch"
)

// NominateRepairMotion searches a bounded set of non-flat residual
// neighborhoods for an alternate translation. Shorter needles can find a
// partially composited moving object even when no complete copy tile
// matches. These votes are only candidates for exact codecs; no pixels
// are omitted and no verified CopyRegion is produced by this function.
func NominateRepairMotion(previous, current PixelReader, repairs []image.Rectangle, excluded []image.Point) []image.Point {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() {
		return nil
	}
	b := current.Bounds()
	var large [4]image.Rectangle
	var total int64
	for _, r := range repairs {
		if r.Empty() || !r.In(b) {
			return nil
		}
		area := int64(r.Dx()) * int64(r.Dy())
		if r.Dx() < 32 || r.Dy() < 16 || area < 16*1024 {
			continue
		}
		total += area
		for i, q := range large {
			if area > int64(q.Dx())*int64(q.Dy()) {
				copy(large[i+1:], large[i:len(large)-1])
				large[i] = r
				break
			}
		}
	}
	// Narrow exposed edges already have exact reference-span codecs.
	if total < 128*1024 {
		return nil
	}
	const width = 4
	const radius = 48
	type vote struct{ count, last int }
	votes := map[image.Point]vote{}
	pair := newRowPair(current, previous, width+2*radius)
	excludedAt := func(o image.Point) bool {
		if o == (image.Point{}) {
			return true
		}
		for _, v := range excluded {
			if v == o {
				return true
			}
		}
		return false
	}
	sample := 0
	for _, r := range large {
		if r.Empty() {
			break
		}
		for sy := 0; sy < 3; sy++ {
			// Stagger the horizontal phase to avoid sampling a repeated
			// glyph column or a single blank run.
			cx := r.Min.X + (r.Dx()-width)*(sy+1)/4
			cy := r.Min.Y + (r.Dy()-2)*(sy+1)/4
			found := false
			var first, next [width * 4]byte
			x, y := cx, cy
			for dy := 0; dy < 4 && !found; dy++ {
				yy := min(r.Max.Y-2, cy+dy)
				for dx := 0; dx < 24; dx += 2 {
					xx := min(r.Max.X-width, max(r.Min.X, cx-12+dx))
					row := scratchRow(current, yy, xx, width, pair.aScratch)
					if len(row) != width*4 {
						continue
					}
					mixed := false
					for j := 4; j < len(row); j += 4 {
						if !bytes.Equal(row[:4], row[j:j+4]) {
							mixed = true
							break
						}
					}
					if !mixed {
						continue
					}
					already := false
					pos := image.Pt(xx, yy)
					for j := -1; j < len(excluded); j++ {
						o := image.Point{}
						if j >= 0 {
							o = excluded[j]
						}
						s := pos.Add(o)
						if s.X >= b.Min.X && s.X+width <= b.Max.X && s.Y >= b.Min.Y && s.Y < b.Max.Y && bytes.Equal(row, scratchRow(previous, s.Y, s.X, width, pair.bScratch)) {
							already = true
							break
						}
					}
					if already {
						continue
					}
					copy(first[:], row)
					copy(next[:], scratchRow(current, yy+1, xx, width, pair.aScratch))
					x, y = xx, yy
					found = true
					break
				}
			}
			if !found {
				continue
			}
			sample++
			match := pixelmatch.New(first[:])
			left, right := max(b.Min.X, x-radius), min(b.Max.X, x+width+radius)
			top, bottom := max(b.Min.Y, y-radius), min(b.Max.Y-2, y+radius)
			for py := top; py <= bottom; py++ {
				hay := scratchRow(previous, py, left, right-left, pair.bScratch)
				var hits [4]int
				start, n := 0, 0
				for n < len(hits) && start+len(first) <= len(hay) {
					j := match.Index(hay[start:])
					if j < 0 {
						break
					}
					j += start
					start = j + 4
					hits[n] = left + j/4
					n++
				}
				for _, px := range hits[:n] {
					o := image.Pt(px-x, py-y)
					if excludedAt(o) || !bytes.Equal(next[:], scratchRow(previous, py+1, px, width, pair.bScratch)) {
						continue
					}
					v, ok := votes[o]
					if v.last == sample || !ok && len(votes) >= 1024 {
						continue
					}
					v.count++
					v.last = sample
					votes[o] = v
				}
			}
		}
	}
	type scored struct {
		o image.Point
		n int
	}
	var scores []scored
	for o, v := range votes {
		if v.count >= 2 {
			scores = append(scores, scored{o, v.count})
		}
	}
	sort.Slice(scores, func(i, j int) bool {
		if scores[i].n != scores[j].n {
			return scores[i].n > scores[j].n
		}
		a, c := scores[i].o, scores[j].o
		if absInt(a.X)+absInt(a.Y) != absInt(c.X)+absInt(c.Y) {
			return absInt(a.X)+absInt(a.Y) < absInt(c.X)+absInt(c.Y)
		}
		if a.Y != c.Y {
			return a.Y < c.Y
		}
		return a.X < c.X
	})
	var out []image.Point
	for _, v := range scores[:min(2, len(scores))] {
		out = append(out, v.o)
	}
	return out
}
