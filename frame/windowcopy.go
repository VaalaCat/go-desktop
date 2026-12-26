package frame

import "image"

// PlanWindowCopy maps a localized, conservative damage set to one verified
// screen-to-screen copy. It is deliberately limited to a single profitable
// copy so protocols with in-place copy operations need no dependency graph.
// Every copy pixel is verified against previous before the caller writes.
// Return repairs to cover all remaining changes in the supplied damage.
func PlanWindowCopy(previous, current PixelReader, damage []image.Rectangle, limit int) (CopyRegion, []image.Rectangle, bool) {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || len(damage) == 0 {
		return CopyRegion{}, nil, false
	}
	bounds := current.Bounds()
	var region image.Rectangle
	for _, r := range damage {
		if r.Empty() || !r.In(bounds) {
			return CopyRegion{}, nil, false
		}
		region = region.Union(r)
	}
	area := int64(region.Dx()) * int64(region.Dy())
	if area < 64*1024 || region.Dx()*4 >= bounds.Dx()*3 || region.Dy()*5 >= bounds.Dy()*4 {
		return CopyRegion{}, nil, false
	}
	_, copies, repairs, ok := PlanCoarseTranslation(previous, current, []image.Rectangle{region}, limit)
	if !ok || len(copies) != 1 {
		return CopyRegion{}, nil, false
	}
	c := copies[0]
	if int64(c.Destination.Dx())*int64(c.Destination.Dy())*4 < area*3 {
		return CopyRegion{}, nil, false
	}
	return c, repairs, true
}
