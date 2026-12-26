package frame

import (
	"bytes"
	"image"
)

// CopyRegion describes an exact copy from an immutable previous snapshot.
// Source pixels are read from the previous generation, never from a partially
// updated destination. Consumers with in-place updates must order moves or
// retain the original source themselves.
type CopyRegion struct {
	Destination image.Rectangle
	Source      image.Point
}

// PlanVerticalCopies finds one bounded vertical scroll displacement and
// verifies every selected source byte against current pixels. The input damage
// must be a conservative, validated list of disjoint rectangles. When no
// profitable translation or no bounded plan exists it returns nil copies and
// the original damage. The heuristic affects bandwidth only, not correctness.
func PlanVerticalCopies(previous, current PixelReader, dirty []image.Rectangle, limit int) ([]CopyRegion, []image.Rectangle) {
	return planVerticalCopies(previous, current, dirty, limit, 0)
}

func planVerticalCopies(previous, current PixelReader, dirty []image.Rectangle, limit, hint int) ([]CopyRegion, []image.Rectangle) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || limit <= 0 || len(dirty) == 0 || len(dirty) > limit {
		return nil, dirty
	}
	bounds := current.Bounds()
	total := int64(0)
	for _, r := range dirty {
		if r.Empty() || !r.In(bounds) {
			return nil, dirty
		}
		total += int64(r.Dx()) * int64(r.Dy())
	}
	// Avoid doing scroll search for trivial updates and marker-only changes.
	if total < 8192 {
		return nil, dirty
	}
	type sample struct {
		x, y, w, rows int
		row           []byte
	}
	// Motion anchors use vertical transitions, not just center rows. A
	// flat 16px UI stripe matches many offsets but its leading edge is
	// much more discriminating. Scan bounded short probes across different
	// residues, and reserve a few distributed contiguous-strip fallback
	// samples for photos and regions with no transitions.
	var samples [24]sample
	used := 0
	var largest [6]image.Rectangle
	for _, r := range dirty {
		a := int64(r.Dx()) * int64(r.Dy())
		for i, q := range largest {
			if a > int64(q.Dx())*int64(q.Dy()) {
				copy(largest[i+1:], largest[i:len(largest)-1])
				largest[i] = r
				break
			}
		}
	}
	add := func(x, y, w, rows int) {
		if used >= len(samples) {
			return
		}
		row := current.Row(y, x, w)
		for _, s := range samples[:used] {
			if s.x == x && s.y == y && s.w == w {
				return
			}
		}
		samples[used] = sample{x, y, w, rows, row}
		used++
	}
	// At most 512 probe rows over the two largest regions. Compare 32
	// pixels, so even a failed search stays bounded on 4K/8K desktops.
	for _, r := range largest[:2] {
		if r.Dx() < 32 || r.Dy() < 8 || r.Dx()*r.Dy() < 4096 {
			continue
		}
		w := min(32, r.Dx())
		x := r.Min.X + (r.Dx()-w)/2
		step := max(1, r.Dy()/256)
		for y := r.Min.Y + 1; y < r.Max.Y-2 && used < 16; y += step {
			row := current.Row(y, x, w)
			if bytes.Equal(row, previous.Row(y, x, w)) || bytes.Equal(row, current.Row(y-1, x, w)) {
				continue
			}
			// Include the exact transition in the sample; flat interiors
			// alone never choose the displacement.
			add(x, y-1, w, min(4, r.Max.Y-y+1))
			// Distribute anchors rather than clustering adjacent rows.
			y += max(3, r.Dy()/24)
		}
	}
	for _, r := range largest {
		if used >= len(samples) {
			break
		}
		if r.Dx() < 16 || r.Dy() < 2 || r.Dx()*r.Dy() < 512 {
			continue
		}
		w := min(128, r.Dx())
		x := r.Min.X + (r.Dx()-w)/2
		for _, y := range []int{r.Min.Y + r.Dy()/4, r.Min.Y + r.Dy()/2 + 1, r.Min.Y + 3*r.Dy()/4} {
			rows := min(8, r.Dy())
			y = min(y, r.Max.Y-rows)
			if bytes.Equal(current.Row(y, x, w), previous.Row(y, x, w)) {
				continue
			}
			add(x, y, w, rows)
		}
	}
	if used == 0 {
		return nil, dirty
	}
	pair := newRowPair(current, previous, bounds.Dx())
	equal := func(y, py, x, w int) bool { a, b := pair.rows(y, py, x, w); return bytes.Equal(a, b) }
	bestOff, bestScore := 0, 0
	// Test a bounded general +/-256 pixel search. Deterministic ordering resolves ties.
	score := func(off int) int {
		n := 0
		for i, s := range samples[:used] {
			// An offset that cannot beat an earlier deterministic candidate
			// or reach half the anchors cannot produce a profitable plan.
			if n+used-i <= bestScore || (n+used-i)*2 < used {
				break
			}
			if s.y+off < bounds.Min.Y || s.y+off+s.rows > bounds.Max.Y || !bytes.Equal(s.row, scratchRow(previous, s.y+off, s.x, s.w, pair.bScratch)) {
				continue
			}
			match := true
			for j := 1; j < s.rows; j++ {
				if !equal(s.y+j, s.y+off+j, s.x, s.w) {
					match = false
					break
				}
			}
			if match {
				n++
			}
		}
		return n
	}
	// A persistent capture may already know a strong candidate from
	// shared shifted bands. Only skip the search if it matches every
	// original anchor; otherwise the deterministic search is unchanged.
	if hint != 0 && hint >= -256 && hint <= 256 {
		if v := score(hint); v == used {
			bestScore, bestOff = v, hint
		}
	}
	if proposal, ok := current.(VerticalCopyProposer); ok && bestScore != used {
		if off, yes := proposal.VerticalCopyHint(previous, largest[0]); yes && off != 0 && off >= -256 && off <= 256 {
			if v := score(off); v == used {
				bestScore, bestOff = v, off
			}
		}
	}
	if bestScore != used {
		for n := 1; n <= min(256, bounds.Dy()-1); n++ {
			for _, off := range [2]int{n, -n} {
				v := score(off)
				if v > bestScore {
					bestScore, bestOff = v, off
				}
				if bestScore == used {
					break
				}
			}
			if bestScore == used {
				break
			}
		}
	}

	if bestScore == 0 || bestScore*2 < used {
		return nil, dirty
	}
	offset := image.Pt(0, bestOff)
	var copies []CopyRegion
	var repair []image.Rectangle
	appendCopy := func(r image.Rectangle) {
		// Merge vertically adjacent verified rectangles with identical x
		// extent. The previous-source relation is the same displacement.
		if n := len(copies); n > 0 {
			last := &copies[n-1]
			if last.Destination.Min.X == r.Min.X && last.Destination.Max.X == r.Max.X && last.Destination.Max.Y <= r.Min.Y && r.Min.Y-last.Destination.Max.Y <= 64 {
				gap := image.Rect(r.Min.X, last.Destination.Max.Y, r.Max.X, r.Min.Y)
				merge := true
				if !gap.Empty() {
					// Extend across verified unchanged gaps only, never overlap
					// another supplied damage rectangle.
					for _, d := range dirty {
						if d.Overlaps(gap) {
							merge = false
							break
						}
					}
					for y := gap.Min.Y; merge && y < gap.Max.Y; y++ {
						if y+bestOff < bounds.Min.Y || y+bestOff >= bounds.Max.Y || !equal(y, y+bestOff, gap.Min.X, gap.Dx()) {
							merge = false
						}
					}
				}
				if merge {
					last.Destination.Max.Y = r.Max.Y
					return
				}
			}
		}
		copies = append(copies, CopyRegion{r, r.Min.Add(offset)})
	}
	appendRepair := func(r image.Rectangle) {
		if n := len(repair); n > 0 {
			last := &repair[n-1]
			if last.Min.X == r.Min.X && last.Max.X == r.Max.X && last.Max.Y == r.Min.Y {
				last.Max.Y = r.Max.Y
				return
			}
		}
		repair = append(repair, r)
	}
	copied := int64(0)
	prover, _ := current.(TranslatedRowsProver)
	for _, r := range dirty {
		if r.Dx()*r.Dy() < 512 {
			appendRepair(r)
			continue
		}
		// Verify one row at a time, grouping consecutive matching rows
		// exactly. This separates newly exposed bands even with partial hints.
		for y := r.Min.Y; y < r.Max.Y; {
			// Only a positive immutable-storage proof can avoid row
			// comparisons. Clamp proof range to valid source geometry.
			if prover != nil && y+bestOff >= bounds.Min.Y && y+bestOff < bounds.Max.Y {
				dst := image.Rect(r.Min.X, y, r.Max.X, min(r.Max.Y, bounds.Max.Y-bestOff))
				if n := prover.ProvenTranslatedRows(previous, dst, dst.Min.Add(offset)); n > 0 && n <= dst.Dy() {
					v := image.Rect(r.Min.X, y, r.Max.X, y+n)
					appendCopy(v)
					copied += int64(r.Dx()) * int64(n)
					y += n
					if len(copies)+len(repair) > limit {
						return nil, dirty
					}
					continue
				}
			}
			row := image.Rect(r.Min.X, y, r.Max.X, y+1)
			if y+bestOff >= bounds.Min.Y && y+bestOff < bounds.Max.Y && equal(y, y+bestOff, r.Min.X, r.Dx()) {
				appendCopy(row)
				copied += int64(r.Dx())
			} else {
				appendRepair(row)
			}
			if len(copies)+len(repair) > limit {
				return nil, dirty
			}
			y++
		}
	}
	if copied < 4096 || copied*4 < total {
		return nil, dirty
	}
	// Gap coalescing must not turn disjoint original regions into
	// overlapping destinations. Keep the same bounded fallback on any
	// overlap (including two independently extended gaps).
	planned := make([]image.Rectangle, 0, len(copies)+len(repair))
	for _, v := range copies {
		planned = append(planned, v.Destination)
	}
	planned = append(planned, repair...)
	for i, r := range planned {
		for _, q := range planned[:i] {
			if r.Overlaps(q) {
				return nil, dirty
			}
		}
	}
	return copies, repair
}

// OrderInPlaceCopies returns an acyclic subset of verified immutable-source
// moves in their safe execution order. A move reads its source before any
// other move overwrites that source. Self-overlap is handled by the caller's
// memmove semantics. Cycles, invalid overlapping destinations, and oversized
// plans fall back to exact pixel repair; no temporary full-frame copy is
// required. This helper is intentionally bounded for wire protocols.
func OrderInPlaceCopies(copies []CopyRegion) []CopyRegion {
	const maxMoves = 32
	if len(copies) == 0 || len(copies) > maxMoves {
		return nil
	}
	var outgoing [maxMoves]uint32
	var incoming [maxMoves]uint8
	for i, a := range copies {
		if a.Destination.Empty() {
			return nil
		}
		src := a.Destination.Add(a.Source.Sub(a.Destination.Min))
		for j, b := range copies {
			if i == j {
				continue
			}
			if a.Destination.Overlaps(b.Destination) {
				return nil
			}
			if src.Overlaps(b.Destination) {
				outgoing[i] |= uint32(1) << j
				incoming[j]++
			}
		}
	}
	out := make([]CopyRegion, 0, len(copies))
	var emitted uint32
	for range copies {
		next := -1
		for i := range copies {
			if emitted&(uint32(1)<<i) == 0 && incoming[i] == 0 {
				next = i
				break
			}
		}
		if next < 0 {
			break
		}
		emitted |= uint32(1) << next
		out = append(out, copies[next])
		for j := range copies {
			if outgoing[next]&(uint32(1)<<j) != 0 {
				incoming[j]--
			}
		}
	}
	return out
}
