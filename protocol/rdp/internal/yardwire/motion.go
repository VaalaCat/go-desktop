package rdp

import (
	"image"
	"sort"

	"github.com/VaalaCat/go-desktop/codec/lossless"

	"github.com/VaalaCat/go-desktop/frame"
)

// Same verified window motion detection as RFB. The GFX wire path applies the
// copy to its own baseline and compares remaining dirty tiles normally.
func inferWindowMove(prev, cur *Frame) (Move, bool) {
	if prev == nil || cur == nil || !cur.DirtyValid || len(cur.Dirty) == 0 {
		return Move{}, false
	}
	a := &frame.Buffer{Width: prev.Width, Height: prev.Height, Stride: prev.Stride, Pix: prev.Pix}
	b := &frame.Buffer{Width: cur.Width, Height: cur.Height, Stride: cur.Stride, Pix: cur.Pix}
	if a.Validate(0) != nil || b.Validate(0) != nil {
		return Move{}, false
	}
	c, _, ok := frame.PlanWindowCopy(a, b, cur.Dirty, 256)
	if !ok {
		return Move{}, false
	}
	return Move{Dst: c.Destination, Src: c.Source}, true
}

type gfxMotionPlanner struct {
	planner  lossless.DeltaPlanner
	cooldown int
	lastArea int64
}

func (p *gfxMotionPlanner) Reset() { *p = gfxMotionPlanner{} }

// inferGFXCopies converts a bounded common immutable-source plan to safe
// in-place RDP SurfaceToSurface copies. A failed search briefly backs off
// unless the damage size materially changes; dense non-motion updates do
// not repeatedly pay the full search cost.
func inferGFXCopies(p *gfxMotionPlanner, prev, cur *Frame, dirty []image.Rectangle) []Move {
	if prev == nil || cur == nil || prev.Width != cur.Width || prev.Height != cur.Height || len(dirty) == 0 {
		p.Reset()
		return nil
	}
	var pixels int64
	var region image.Rectangle
	for _, r := range dirty {
		pixels += int64(r.Dx()) * int64(r.Dy())
		region = region.Union(r)
	}
	// Standard planar already handles small edits and window movement
	// cheaply. Reserve the deeper shared search for broad desktop motion.
	// Native reported moves retain the direct path for localized regions.
	if pixels < 64*1024 || int64(region.Dx())*int64(region.Dy())*4 < int64(cur.Width)*int64(cur.Height) {
		p.Reset()
		return nil
	}
	if p.cooldown > 0 && pixels*2 >= p.lastArea && pixels <= p.lastArea*2 {
		p.cooldown--
		return nil
	}
	p.lastArea = pixels
	a := &frame.Buffer{Width: prev.Width, Height: prev.Height, Stride: prev.Stride, Pix: prev.Pix}
	b := &frame.Buffer{Width: cur.Width, Height: cur.Height, Stride: cur.Stride, Pix: cur.Pix}
	if a.Validate(0) != nil || b.Validate(0) != nil {
		p.Reset()
		return nil
	}
	d := p.planner.Plan(a, b, dirty, 256, true, true)
	// Bound the dependency graph and prefer larger copies. A dropped or
	// cyclic move is simply covered by the final exact bitmap comparison.
	area := func(c frame.CopyRegion) int64 { return int64(c.Destination.Dx()) * int64(c.Destination.Dy()) }
	if len(d.Copies) > 16 {
		sort.Slice(d.Copies, func(i, j int) bool { return area(d.Copies[i]) > area(d.Copies[j]) })
		d.Copies = d.Copies[:16]
	}
	ordered := frame.OrderInPlaceCopies(d.Copies)
	var covered int64
	for _, c := range ordered {
		covered += area(c)
	}
	if covered < 64*1024 || covered*4 < pixels {
		p.cooldown = 3
		return nil
	}
	p.cooldown = 0
	moves := make([]Move, 0, len(ordered))
	for _, c := range ordered {
		moves = append(moves, Move{Dst: c.Destination, Src: c.Source})
	}
	return moves
}
