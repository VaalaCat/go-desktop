// Cursor shapes and positions are separate from the screen pixel stream.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
)

const MaxCursorDimension = 512

// Cursor is an immutable snapshot of the native pointer. Shape is tightly or
// conventionally strided straight-alpha NRGBA with origin (0,0). Hotspot is in
// shape pixels; Position is that hotspot in the captured screen's pixel space.
// A consumer may retain Shape until it no longer needs it; a source must never
// mutate published pixels. Visibility is relative to the selected screen.
// ShapeID changes when pixels or hotspot change; movement does not change it.
// A hidden cursor may still carry its last known shape.
type Cursor struct {
	Shape             *image.NRGBA
	Hotspot, Position image.Point
	Visible           bool
	ShapeID           uint64
}

// Validate checks the geometry and storage before consuming a cursor from a
// provider. Large cursors are bounded independently from framebuffer limits.
func (c Cursor) Validate() error {
	if c.Shape == nil {
		if c.Visible {
			return fmt.Errorf("desktop: visible cursor without image")
		}
		return nil
	}
	b := c.Shape.Bounds()
	if b.Min != (image.Point{}) || b.Empty() || b.Dx() > MaxCursorDimension || b.Dy() > MaxCursorDimension ||
		!c.Hotspot.In(b) || c.Shape.Stride < b.Dx()*4 || c.Shape.Stride > len(c.Shape.Pix)/b.Dy() {
		return fmt.Errorf("desktop: invalid cursor image layout or hotspot")
	}
	return nil
}

var ErrCursorUnavailable = errors.New("desktop: independent cursor unavailable")

// CursorSource is optional: a backend without a separate cursor must not
// manufacture a shape or report an already embedded pointer as independent.
type CursorSource interface {
	// CursorSnapshot atomically returns the latest immutable pointer and a
	// channel closed upon the next change or termination. It must honor ctx.
	CursorSnapshot(context.Context) (Cursor, <-chan struct{}, error)
}
