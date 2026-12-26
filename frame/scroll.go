package frame

import (
	"bytes"
	"image"
	"sort"
)

// PlanCoarseScroll tries a verified large-area move before expensive fine
// damage refinement. The coarse rectangle is the conservative hint union
// (or full bounds if hints are unknown); every emitted move is compared
// byte-for-byte with the immutable baseline. Only new non-moved pixels
// need fine refinement. If the verified copy does not dominate, leave
// the normal DiffRects + PlanVerticalCopies route unchanged.
//
// The returned coarse Damage is suitable for using an already verified
// copy/repair plan. The copies and repair rectangles cover all changed
// pixels inside Damage and are disjoint. No move is inferred from hashes.
func PlanCoarseScroll(previous, current PixelReader, hints []image.Rectangle, limit int) (damage []image.Rectangle, copies []CopyRegion, repair []image.Rectangle, ok bool) {
	return planCoarseScroll(previous, current, hints, limit, false, 0)
}

// PlanCoarseScrollCoalesced permits compact wider repair rectangles when the
// caller can encode unchanged pixels efficiently with a masked delta codec.
// It never broadens across a verified copy destination.
func PlanCoarseScrollCoalesced(previous, current PixelReader, hints []image.Rectangle, limit int) (damage []image.Rectangle, copies []CopyRegion, repair []image.Rectangle, ok bool) {
	return planCoarseScroll(previous, current, hints, limit, true, 0)
}

// PlanCoarseScrollWithHint tries the last verified vertical motion before
// the bounded sample search. A hint never substitutes for exact pixel proof.
func PlanCoarseScrollWithHint(previous, current PixelReader, hints []image.Rectangle, limit int, coalesced bool, verticalHint int) ([]image.Rectangle, []CopyRegion, []image.Rectangle, bool) {
	return planCoarseScroll(previous, current, hints, limit, coalesced, verticalHint)
}
func planCoarseScroll(previous, current PixelReader, hints []image.Rectangle, limit int, coalesced bool, verticalHint int) (damage []image.Rectangle, copies []CopyRegion, repair []image.Rectangle, ok bool) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || limit < 2 {
		return nil, nil, nil, false
	}
	bounds := current.Bounds()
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
	regions := []image.Rectangle{region}
	area := int64(region.Dx()) * int64(region.Dy())
	if compact := compactScrollHints(hints, bounds); len(compact) > 0 {
		var hinted int64
		for _, r := range compact {
			hinted += int64(r.Dx()) * int64(r.Dy())
		}
		if hinted < area {
			regions = compact
			area = hinted
		}
	}
	// Don't pay a coarse move search for small UI patches or narrow video.
	if area < 256*1024 || area*4 < int64(bounds.Dx())*int64(bounds.Dy()) {
		return nil, nil, nil, false
	}
	copies, rough := planVerticalCopies(previous, current, regions, limit, verticalHint)
	var moved int64
	for _, c := range copies {
		moved += int64(c.Destination.Dx()) * int64(c.Destination.Dy())
	}
	if len(copies) == 0 || len(copies) > 8 {
		return nil, nil, nil, false
	}
	// A vertical document scroll often has a fixed toolbar or scrollbar
	// at one edge. Full-width row verification marks those rows as repairs
	// even though the middle is exact moved pixels. Carve verified interior
	// spans out of these repairs before refining the true side damage.
	// This keeps wire CopyRegion unchanged and all destinations disjoint.
	if coalesced && len(copies) > 0 {
		off := copies[0].Source.Sub(copies[0].Destination.Min)
		var remaining []image.Rectangle
		for _, r := range rough {
			if len(copies) < 16 {
				if moved, sides, yes := carveScrollRepair(previous, current, r, off); yes {
					copies = append(copies, moved)
					remaining = append(remaining, sides...)
					continue
				}
			}
			remaining = append(remaining, r)
		}
		rough = remaining
		// Stable rectangle order for reproducible payloads.
		sort.SliceStable(copies, func(i, j int) bool {
			a, b := copies[i].Destination.Min, copies[j].Destination.Min
			if a.Y != b.Y {
				return a.Y < b.Y
			}
			return a.X < b.X
		})
	}
	moved = 0
	for _, c := range copies {
		moved += int64(c.Destination.Dx()) * int64(c.Destination.Dy())
	}
	if moved*4 < area*3 {
		return nil, nil, nil, false
	}
	// Refine each repair separately to keep the destination disjoint from
	// the verified copies. Never use a union spanning a copied rectangle.
	for _, r := range rough {
		left := limit - len(copies) - len(repair)
		if left <= 0 {
			return nil, nil, nil, false
		}
		// A solid newly exposed band is already one cheap fill (or a
		// very small compressed rectangle), even if some pixels match the
		// baseline. Avoid fragmenting it through tile refinement.
		if _, solid := SolidBGRA(current, r); solid {
			repair = append(repair, r)
			continue
		}
		refined := DiffRects(previous, current, []image.Rectangle{r}, left)
		if refined == nil || (coalesced && len(refined) > 3 && int64(r.Dx())*int64(r.Dy()) <= 256*1024) {
			repair = append(repair, r)
		} else {
			repair = append(repair, refined...)
		}
		if len(copies)+len(repair) > limit {
			return nil, nil, nil, false
		}
	}
	return regions, copies, repair, true
}

// compactScrollHints conservatively merges overlapping or abutting aligned
// damage spans across skipped acquisitions. It bounds work, preserves remote
// small islands, and never infers a move from hints alone.
func compactScrollHints(hints []image.Rectangle, bounds image.Rectangle) []image.Rectangle {
	if len(hints) < 2 || len(hints) > maxDamageRects {
		return nil
	}
	out := make([]image.Rectangle, 0, min(32, len(hints)))
	for _, r := range hints {
		if r.Empty() || !r.In(bounds) {
			return nil
		}
		for i := 0; i < len(out); {
			q := out[i]
			adjacent := r.Min.X == q.Min.X && r.Max.X == q.Max.X && (r.Min.Y == q.Max.Y || r.Max.Y == q.Min.Y) ||
				r.Min.Y == q.Min.Y && r.Max.Y == q.Max.Y && (r.Min.X == q.Max.X || r.Max.X == q.Min.X)
			if r.Overlaps(q) || adjacent {
				r = r.Union(q)
				out[i] = out[len(out)-1]
				out = out[:len(out)-1]
				i = 0
			} else {
				i++
			}
		}
		if len(out) >= 32 {
			return nil
		}
		out = append(out, r)
	}
	return out
}

// carveScrollRepair discovers a wide exact translated interior using a few
// row probes, then verifies the candidate over every row. Any failed
// verification rejects the entire carve; it never authorizes a partial copy.
// Input is a noncopy rectangle from the coarse vertical plan.
func carveScrollRepair(prev, cur PixelReader, r image.Rectangle, off image.Point) (CopyRegion, []image.Rectangle, bool) {
	if off.X != 0 || off.Y == 0 || r.Dx() < 128 || r.Dy() < 2 || int64(r.Dx())*int64(r.Dy()) < 2048 {
		return CopyRegion{}, nil, false
	}
	inside := r.Intersect(cur.Bounds().Sub(off))
	if inside.Dy() < 2 {
		return CopyRegion{}, nil, false
	}
	p := newRowPair(cur, prev, inside.Dx())
	w := inside.Dx()
	// Center half must match each probe. Binary search the largest exact
	// contiguous span to its left/right rather than scanning per pixel.
	left, right := w/4, w-w/4
	for n := 0; n < min(6, inside.Dy()); n++ {
		y := inside.Min.Y + n*(inside.Dy()-1)/max(1, min(6, inside.Dy())-1)
		a, b := p.rows(y, y+off.Y, inside.Min.X, w)
		if !bytes.Equal(a[(w/4)*4:(w-w/4)*4], b[(w/4)*4:(w-w/4)*4]) {
			return CopyRegion{}, nil, false
		}
		// Do not widen limits from a previous probe; intersect the exact
		// matching intervals using the original center seed.
		lo, hi := 0, w/4
		for lo < hi {
			mid := (lo + hi) / 2
			if bytes.Equal(a[mid*4:w/2*4], b[mid*4:w/2*4]) {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		l := lo
		lo, hi = w-w/4, w
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if bytes.Equal(a[w/2*4:mid*4], b[w/2*4:mid*4]) {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		if n == 0 {
			left, right = l, lo
		} else {
			left = max(left, l)
			right = min(right, lo)
		}
		if right-left < w*3/4 {
			return CopyRegion{}, nil, false
		}
	}
	inner := image.Rect(inside.Min.X+left, inside.Min.Y, inside.Min.X+right, inside.Max.Y)
	if inner == r || inner.Empty() {
		return CopyRegion{}, nil, false
	}
	for y := inner.Min.Y; y < inner.Max.Y; y++ {
		a, b := p.rows(y, y+off.Y, inner.Min.X, inner.Dx())
		if !bytes.Equal(a, b) {
			return CopyRegion{}, nil, false
		}
	}
	var sides []image.Rectangle
	for _, q := range []image.Rectangle{
		image.Rect(r.Min.X, r.Min.Y, r.Max.X, inner.Min.Y),
		image.Rect(r.Min.X, inner.Max.Y, r.Max.X, r.Max.Y),
		image.Rect(r.Min.X, inner.Min.Y, inner.Min.X, inner.Max.Y),
		image.Rect(inner.Max.X, inner.Min.Y, r.Max.X, inner.Max.Y),
	} {
		if !q.Empty() {
			sides = append(sides, q)
		}
	}
	return CopyRegion{Destination: inner, Source: inner.Min.Add(off)}, sides, true
}
