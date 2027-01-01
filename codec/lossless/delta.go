package lossless

import (
	"bytes"
	"image"
	"slices"

	"github.com/VaalaCat/go-desktop/frame"
)

// DeltaPlan is protocol-neutral: verified copy sources are in the immutable
// prior image, and Repairs supply fresh exact pixels. Damage conservatively
// covers both. A nil Damage means the bounded refinement was not possible
// and the caller must send a complete picture.
type DeltaPlan struct {
	Damage   []image.Rectangle
	Copies   []frame.CopyRegion
	Repairs  []image.Rectangle
	Prepared bool
}

// PlanDelta chooses the bounded exact motion/difference strategy separately
// from the wire codec and from operating-system capture.
func PlanDelta(previous, current frame.PixelReader, hints []image.Rectangle, limit int, allowCopy, allowSparse bool) DeltaPlan {
	return planDelta(previous, current, hints, limit, allowCopy, allowSparse, image.Point{})
}

// DeltaPlanner remembers one verified dominant motion vector per stream. It
// retains no pixels and is intended for a single serialized producer. The
// previous vector is a search hint only; a mismatch takes the normal path.
// Zero value works and Reset discards the hint on source changes.
type DeltaPlanner struct {
	motion       image.Point
	prior        frame.CopyRegion
	motions      [4]image.Point
	motionCount  int
	repairHints  [2]image.Point
	repairCount  int
	repairTried  bool
	broadMotion  bool
	movedPixels  int64
	repairPixels int64
}

// Reset forgets the previous motion hint.
func (p *DeltaPlanner) Reset() { *p = DeltaPlanner{} }

// Plan verifies and remembers a useful vector for a subsequent update.
func (p *DeltaPlanner) Plan(previous, current frame.PixelReader, hints []image.Rectangle, limit int, allowCopy, allowSparse bool) DeltaPlan {
	return p.PlanWithMotionHints(previous, current, hints, limit, allowCopy, allowSparse, nil)
}

// PlanWithMotionHints reuses OS/source-nominated offsets before image-based
// motion discovery. Candidates never authorize a copy until verification.
func (p *DeltaPlanner) PlanWithMotionHints(previous, current frame.PixelReader, hints []image.Rectangle, limit int, allowCopy, allowSparse bool, motions []image.Point) DeltaPlan {
	var d DeltaPlan
	if allowCopy {
		d = PlanSourceMotion(previous, current, hints, limit, motions)
	}
	priorHints, priorCount := p.repairHints, p.repairCount
	// Recent broad, single-vector tile plans can be reverified without
	// a second motion search. If coverage falls materially, redo discovery.
	if !d.Prepared && hints == nil && allowCopy && allowSparse && p.broadMotion && current != nil {
		if damage, copies, repairs, ok := frame.PlanTranslationFrom(previous, current, current.Bounds(), p.motion, limit); ok {
			var moved, residual int64
			for _, c := range copies {
				moved += int64(c.Destination.Dx()) * int64(c.Destination.Dy())
			}
			for _, r := range repairs {
				residual += int64(r.Dx()) * int64(r.Dy())
			}
			if moved*4 >= p.movedPixels*3 && residual*4 <= p.repairPixels*5 {
				d = DeltaPlan{damage, copies, repairs, true}
			}
		}
	}
	if !d.Prepared && hints == nil && allowCopy && allowSparse && p.motionCount >= 2 {
		if damage, copies, repairs, ok := frame.PlanMultiTranslationFrom(previous, current, nil, limit, p.motions[:p.motionCount]); ok {
			d = DeltaPlan{damage, copies, repairs, true}
		}
	}
	if !d.Prepared && hints == nil && allowCopy && allowSparse && p.motion.X != 0 {
		if damage, copies, repairs, ok := frame.PlanPredictedWindowMove(previous, current, p.prior, limit); ok {
			d = DeltaPlan{damage, copies, repairs, true}
		}
	}
	if !d.Prepared {
		d = planDelta(previous, current, hints, limit, allowCopy, allowSparse, p.motion)
	}
	p.Reset()
	var best int64
	for _, c := range d.Copies {
		v := c.Source.Sub(c.Destination.Min)
		if v != (image.Point{}) && p.motionCount < len(p.motions) && !slices.Contains(p.motions[:p.motionCount], v) {
			p.motions[p.motionCount] = v
			p.motionCount++
		}
		area := int64(c.Destination.Dx()) * int64(c.Destination.Dy())
		p.movedPixels += area
		if area > best && area >= 64*1024 {
			best = area
			p.motion = c.Source.Sub(c.Destination.Min)
			p.prior = c
		}
	}
	for _, r := range d.Repairs {
		p.repairPixels += int64(r.Dx()) * int64(r.Dy())
	}
	p.broadMotion = p.motionCount == 1 && p.motion != (image.Point{}) && len(d.Copies) >= 8 && p.repairPixels >= 128*1024
	// A translucent region may have useful alternate exact references
	// without any independently matching full copy tile. Retain nominated
	// vectors as hints only, and recheck their usefulness on the next
	// frame before paying for another neighborhood search.
	if allowCopy && allowSparse && p.motionCount == 1 && len(d.Copies) >= 2 {
		p.repairTried = true
		primary := p.motions[0]
		for _, candidate := range priorHints[:priorCount] {
			if repairHintUseful(previous, current, d.Repairs, primary, candidate) {
				p.repairHints[p.repairCount] = candidate
				p.repairCount++
			}
		}
		if p.repairCount == 0 {
			for _, v := range frame.NominateRepairMotion(previous, current, d.Repairs, p.motions[:p.motionCount]) {
				if p.repairCount == len(p.repairHints) {
					break
				}
				p.repairHints[p.repairCount] = v
				p.repairCount++
			}
		}
	}
	return d
}

// PlanSourceMotion verifies producer-nominated offsets against actual prior
// and current exact pixels. It returns an empty, unprepared plan on failure;
// callers continue with normal discovery. In-place protocol adapters must
// order and validate copy dependencies before emitting them.
func PlanSourceMotion(previous, current frame.PixelReader, hints []image.Rectangle, limit int, motions []image.Point) DeltaPlan {
	var d DeltaPlan
	if previous != nil && current != nil && previous.Bounds() == current.Bounds() && len(motions) > 0 {
		candidates := frame.NewMotionHints(1, motions).Vectors
		region := current.Bounds()
		if hints != nil {
			region = image.Rectangle{}
			for _, r := range hints {
				if r.Empty() || !r.In(current.Bounds()) {
					region = image.Rectangle{}
					break
				}
				region = region.Union(r)
			}
		}
		if !region.Empty() {
			if len(candidates) > 1 {
				if damage, copies, repairs, ok := frame.PlanMultiTranslationFrom(previous, current, hints, limit, candidates); ok {
					d = DeltaPlan{damage, copies, repairs, true}
				}
			}
			for _, motion := range candidates {
				if d.Prepared {
					break
				}
				if damage, copies, repairs, ok := frame.PlanTranslationFrom(previous, current, region, motion, limit); ok {
					d = DeltaPlan{damage, copies, repairs, true}
				}
			}
		}
	}
	return d
}

// RepairMotionHints returns private nomination results for the most recent
// Plan call. The values are not copy proofs; a codec must verify pixels.
func (p *DeltaPlanner) RepairMotionHints() ([]image.Point, bool) {
	return append([]image.Point(nil), p.repairHints[:p.repairCount]...), p.repairTried
}

func repairHintUseful(previous, current frame.PixelReader, repairs []image.Rectangle, primary, candidate image.Point) bool {
	if candidate == (image.Point{}) || candidate == primary {
		return false
	}
	var largest [3]image.Rectangle
	for _, r := range repairs {
		area := int64(r.Dx()) * int64(r.Dy())
		if area < 16*1024 || area > MaxMotionMaskPixels || r.Dx() < 32 || r.Dy() < 16 {
			continue
		}
		for i, q := range largest {
			if area > int64(q.Dx())*int64(q.Dy()) {
				copy(largest[i+1:], largest[i:len(largest)-1])
				largest[i] = r
				break
			}
		}
	}
	vectors := []image.Point{{}, primary, candidate}
	for _, r := range largest {
		if r.Empty() {
			break
		}
		first, ok := SelectMotionReference(previous, current, r, vectors)
		if !ok {
			continue
		}
		if first.Sub(r.Min) == candidate {
			return true
		}
		if second, ok := SelectSecondaryMotionReference(previous, current, r, first, vectors); ok && second.Sub(r.Min) == candidate {
			return true
		}
	}
	return false
}

func planDelta(previous, current frame.PixelReader, hints []image.Rectangle, limit int, allowCopy, allowSparse bool, motion image.Point) DeltaPlan {
	var longMotion, dense bool
	// Broad sparse activity (e.g. changing sampled chart lines) is a
	// particularly bad match for motion search or tiny dirty rectangles.
	// This is a policy hint only; the mask still verifies all source bytes.
	if allowSparse && previous != nil && current != nil && previous.Bounds() == current.Bounds() {
		sparse, local, localized, broad := classifyChanges(previous, current, hints)
		dense = broad
		if sparse {
			r := current.Bounds()
			return DeltaPlan{Damage: []image.Rectangle{r}, Repairs: []image.Rectangle{r}, Prepared: allowCopy}
		}
		if localized && hints == nil && allowCopy {
			if r, ok := frame.ChangedBounds(previous, current); ok {
				if r.Empty() {
					return DeltaPlan{Damage: []image.Rectangle{}, Repairs: []image.Rectangle{}, Prepared: allowCopy}
				}
				hints = []image.Rectangle{r}
				longMotion = true
			}
		}
		if local {
			// The samples are only a routing hint: exact fine differences
			// establish the real area. Small edits don't need two global
			// motion searches; a wider unexpected delta still gets motion.
			if d := frame.DiffRects(previous, current, hints, limit); d != nil {
				var area int64
				for _, r := range d {
					area += int64(r.Dx()) * int64(r.Dy())
				}
				b := current.Bounds()
				if area <= 64*1024 && area*8 <= int64(b.Dx())*int64(b.Dy()) {
					return DeltaPlan{Damage: d, Repairs: d, Prepared: allowCopy}
				}
				hints = d
			}
		}
	}
	if allowCopy {
		// Local windows often translate diagonally/horizontally. Avoid
		// paying the full vertical search before an exact 2D candidate
		// when the verified damage bound occupies a narrow viewport.
		if len(hints) == 1 && current != nil {
			r, b := hints[0], current.Bounds()
			if r.In(b) && r.Dx()*4 < b.Dx()*3 && r.Dy()*5 < b.Dy()*4 {
				if motion != (image.Point{}) {
					if d, c, repair, ok := frame.PlanEnvelopeTranslation(previous, current, r, motion, limit); ok {
						return DeltaPlan{d, c, repair, true}
					}
				}
				if d, c, repair, ok := frame.PlanCoarseTranslation(previous, current, hints, limit); ok {
					return preferMultiMotion(previous, current, hints, limit, DeltaPlan{d, c, repair, true})
				}
			}
		}
		verticalHint := 0
		if motion.X == 0 {
			verticalHint = motion.Y
		}
		if d, c, r, ok := frame.PlanCoarseScrollWithHint(previous, current, hints, limit, allowSparse, verticalHint); ok {
			return preferMultiMotion(previous, current, hints, limit, DeltaPlan{d, c, r, true})
		}
		if d, c, r, ok := frame.PlanCoarseTranslation(previous, current, hints, limit); ok {
			return preferMultiMotion(previous, current, hints, limit, DeltaPlan{d, c, r, true})
		}
		if d, c, r, ok := frame.PlanMultiTranslation(previous, current, hints, limit); ok {
			return DeltaPlan{d, c, r, true}
		}
	}
	// A dense, whole-image update with no verified motion can skip
	// expensive fine tile refinement. The full area is conservative:
	// no sampled pixel is considered unchanged. Sparse/temporal/full
	// codecs still determine the actual representation and every byte
	// is reconstructed. Limit this policy to unknown full-frame damage.
	if dense && hints == nil && allowSparse && allowCopy {
		all := current.Bounds()
		return DeltaPlan{Damage: []image.Rectangle{all}, Repairs: []image.Rectangle{all}, Prepared: true}
	}
	damage := frame.DiffRects(previous, current, hints, limit)
	if damage == nil && longMotion && len(hints) == 1 && allowCopy {
		if d, c, r, ok := frame.PlanLongTranslation(previous, current, hints[0], limit); ok {
			return DeltaPlan{d, c, r, true}
		}
	}
	// Dense fragmentation (oscillating chart/text) can exceed the old rect
	// cap despite changing very few pixels. Give the masked codec a single
	// conservative full-area candidate; exact encoding can still fall back.
	if damage == nil && allowSparse && previous != nil && current != nil && previous.Bounds() == current.Bounds() {
		damage = []image.Rectangle{current.Bounds()}
		if allowCopy {
			return DeltaPlan{Damage: damage, Repairs: damage, Prepared: true}
		}
	}
	return DeltaPlan{Damage: damage}
}

// Sample short runs on rows that actually changed. Narrow/local edits stay
// on the rectangle path; high-density changed blocks stay on motion/video.
func classifyChanges(prev, cur frame.PixelReader, hints []image.Rectangle) (sparse, local, localized, dense bool) {
	b := cur.Bounds()
	if b.Dx()*b.Dy() < 512*1024 || b.Dx() < 256 || b.Dy() < 128 {
		return false, false, false, false
	}
	if hints != nil {
		var r image.Rectangle
		for _, h := range hints {
			if !h.In(b) || h.Empty() {
				return false, false, false, false
			}
			r = r.Union(h)
		}
		if r.Dx()*r.Dy()*2 < b.Dx()*b.Dy() {
			return false, int64(r.Dx())*int64(r.Dy()) <= 64*1024, false, false
		}
	}
	different, rows, groups, changed := 0, 0, 0, 0
	for y := b.Min.Y; y < b.Max.Y; y += max(1, b.Dy()/48) {
		a, z := prev.Row(y, b.Min.X, b.Dx()), cur.Row(y, b.Min.X, b.Dx())
		rows++
		if bytes.Equal(a, z) {
			continue
		}
		different++
		for x := (y % 13); x+8 <= b.Dx(); x += max(8, b.Dx()/48) {
			groups++
			if !bytes.Equal(a[x*4:(x+8)*4], z[x*4:(x+8)*4]) {
				changed++
			}
		}
	}
	return rows > 0 && different*4 >= rows*3 && groups > 0 && changed*10 < groups, rows > 0 && different*8 <= rows, rows > 0 && different*8 > rows && different*4 < rows*3, rows > 0 && different*16 >= rows*15 && groups > 0 && changed*100 >= groups*98
}

// A secondary motion search is reserved for material residual regions. Keep
// the existing fast path for ordinary scrolls and never enlarge the amount
// of repaired pixels merely to select more vectors.
func preferMultiMotion(previous, current frame.PixelReader, hints []image.Rectangle, limit int, old DeltaPlan) DeltaPlan {
	pixels := func(rs []image.Rectangle) int64 {
		var area int64
		for _, r := range rs {
			area += int64(r.Dx()) * int64(r.Dy())
		}
		return area
	}
	residual := pixels(old.Repairs)
	if residual < 64*1024 {
		return old
	}
	// First refine only the old plan's large disjoint repairs. The
	// primary move has already been verified; avoid its second full
	// scan when a separate viewport supplies a straightforward vector.
	refined := DeltaPlan{Damage: old.Damage, Copies: append([]frame.CopyRegion(nil), old.Copies...), Prepared: true}
	known := [4]image.Point{}
	knownN := 0
	addVector := func(off image.Point) bool {
		for _, have := range known[:knownN] {
			if have == off {
				return true
			}
		}
		if knownN == len(known) {
			return false
		}
		known[knownN] = off
		knownN++
		return true
	}
	for _, c := range old.Copies {
		if !addVector(c.Source.Sub(c.Destination.Min)) {
			return old
		}
	}
	probes := 0
	for _, q := range old.Repairs {
		remaining := limit - len(refined.Copies) - len(refined.Repairs)
		if probes < 4 && knownN < len(known) && remaining > 1 && int64(q.Dx())*int64(q.Dy()) >= 64*1024 {
			probes++
			_, c, r, ok := frame.PlanCoarseTranslation(previous, current, []image.Rectangle{q}, remaining)
			// A local translation planner emits a single vector. Keep
			// refinement only if it fits both the rectangle and vector caps.
			if ok && len(c) > 0 && addVector(c[0].Source.Sub(c[0].Destination.Min)) {
				refined.Copies = append(refined.Copies, c...)
				refined.Repairs = append(refined.Repairs, r...)
				continue
			}
		}
		refined.Repairs = append(refined.Repairs, q)
	}
	if len(refined.Copies)+len(refined.Repairs) <= limit && knownN > 1 && pixels(refined.Repairs)*4 < residual*3 {
		return refined
	}
	d, c, r, ok := frame.PlanMultiTranslation(previous, current, hints, limit)
	if ok && pixels(r)*4 < residual*3 {
		return DeltaPlan{d, c, r, true}
	}
	return old
}
