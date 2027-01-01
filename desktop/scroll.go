package desktop

import (
	"image"
)

// ScrollUnit is an explicit physical input unit, also used as a capability
// mask. A pixel delta must never silently turn into a wheel detent.
type ScrollUnit uint8

const (
	ScrollPixels   ScrollUnit = 1 << iota
	ScrollWheel120            // 120 units per wheel detent; fractional detents allowed
)

// ScrollDevice advertises which precise input units can be injected on the
// currently selected target. A wheel-only device does not promise pixels.
type ScrollDevice interface {
	ScrollCapabilities() ScrollUnit
}

func ScrollCapabilities(source any) ScrollUnit {
	if d, ok := source.(ScrollDevice); ok {
		return d.ScrollCapabilities() & (ScrollPixels | ScrollWheel120)
	}
	return 0
}

func (u ScrollUnit) Has(required ScrollUnit) bool {
	return required != 0 && u&required == required
}

// ScrollEvent constructs a precise two-axis scroll relative to the selected
// surface. Positive X scrolls right; positive Y scrolls down. Pixel deltas
// represent native logical scroll units, independent of capture scaling.
func ScrollEvent(position image.Point, unit ScrollUnit, dx, dy int32) Event {
	return Event{Kind: Scroll, Position: position, ScrollUnit: unit, ScrollX: dx, ScrollY: dy}
}

func (e Event) ValidateScroll() error {
	if e.Kind != Scroll || (e.ScrollUnit != ScrollPixels && e.ScrollUnit != ScrollWheel120) ||
		e.ScrollX < -32767 || e.ScrollX > 32767 || e.ScrollY < -32767 || e.ScrollY > 32767 ||
		(e.ScrollX == 0 && e.ScrollY == 0 && !e.ScrollEnd) ||
		(e.ScrollEnd && e.ScrollUnit != ScrollPixels) ||
		e.Position.X < 0 || e.Position.Y < 0 || e.Position.X > 65535 || e.Position.Y > 65535 ||
		(e.FrameSize != (image.Point{}) && (e.FrameSize.X <= 0 || e.FrameSize.Y <= 0 || e.FrameSize.X > 65535 || e.FrameSize.Y > 65535 || !e.Position.In(image.Rectangle{Max: e.FrameSize}))) {
		return ErrUnsupportedInput
	}
	return nil
}
