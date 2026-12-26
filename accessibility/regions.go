package accessibility

import (
	"image"
	"time"
)

// CoordinateSpace identifies a platform-reported global screen coordinate
// convention. It is not a scale factor or the pixel space of one captured
// display: the host must supply its own DPI/rotation/crop mapping.
type CoordinateSpace string

const (
	ATSPIScreen    CoordinateSpace = "atspi-screen"
	AXScreenPoints CoordinateSpace = "ax-screen-points"
	UIAScreen      CoordinateSpace = "uia-screen"
)

// RegionHint contains geometry and non-text semantics for rendering/debug
// policies. No element name, text value or live action reference is carried.
// It is a hint, not evidence of pixel change or permission to inject input.
type RegionHint struct {
	Rect                         image.Rectangle
	Role                         string
	Focused, Editable, Protected bool
}

// RegionHints projects an explicitly authorized UI tree into the selected
// capture's pixel viewport. The tree is usable only when BOTH ends of its
// non-atomic observation interval are within maxSkew of frameAt. The caller
// must provide timestamps in the same clock domain and an explicit transform
// for the selected display. Unknown/unmappable elements are omitted.
// This function never accesses the desktop or changes capture/codec policy.
func (t Tree) RegionHints(frameAt time.Time, maxSkew time.Duration, viewport image.Rectangle, project func(CoordinateSpace, Bounds) (image.Rectangle, bool)) ([]RegionHint, error) {
	if project == nil || viewport.Empty() || maxSkew <= 0 || maxSkew > 5*time.Second || len(t.Elements) > 2048 {
		return nil, ErrLimit
	}
	if t.Coordinates != ATSPIScreen && t.Coordinates != AXScreenPoints && t.Coordinates != UIAScreen {
		return nil, ErrUnsupported
	}
	from, until := t.ObservedFrom, t.ObservedUntil
	if frameAt.IsZero() || from.IsZero() || until.IsZero() || until.Before(from) || t.ExpiresAt.IsZero() || frameAt.After(t.ExpiresAt) {
		return nil, ErrStaleElement
	}
	if frameAt.Before(until.Add(-maxSkew)) || frameAt.After(from.Add(maxSkew)) {
		return nil, ErrStaleElement
	}
	out := make([]RegionHint, 0, min(len(t.Elements), 128))
	for _, e := range t.Elements {
		if e.Bounds == nil || !e.State.Visible || !e.State.Showing || e.Bounds.Width <= 0 || e.Bounds.Height <= 0 {
			continue
		}
		r, ok := project(t.Coordinates, *e.Bounds)
		if !ok || r.Empty() {
			continue
		}
		r = r.Intersect(viewport)
		if r.Empty() {
			continue
		}
		out = append(out, RegionHint{Rect: r, Role: e.Role, Focused: e.State.Focused, Editable: e.State.Editable, Protected: e.State.Protected})
	}
	return out, nil
}
