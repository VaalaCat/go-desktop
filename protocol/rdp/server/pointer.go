package server

import (
	"bytes"
	"context"
	"image"

	"github.com/VaalaCat/go-desktop/desktop"
	yard "github.com/tailscale/yardparty/rdp"
)

type pointerAdapter struct {
	ctx           context.Context
	source        desktop.CursorSource
	sourceShape   *image.NRGBA
	sourceHotspot image.Point
	wireShape     *yard.PointerShape
	seq           uint64
}

const maxRDPPointerSize = 96 // pinned Yardparty standard pointer size

func (a *pointerAdapter) Pointer() (yard.PointerState, error) {
	c, _, err := a.source.CursorSnapshot(a.ctx)
	if err != nil {
		return yard.PointerState{}, err
	}
	if err = c.Validate(); err != nil {
		return yard.PointerState{}, err
	}
	if !c.Visible {
		return yard.PointerState{Visible: false}, nil
	}
	if c.Position.X < 0 || c.Position.Y < 0 || c.Position.X > 65535 || c.Position.Y > 65535 {
		return yard.PointerState{}, desktop.ErrCursorUnavailable
	}
	state := yard.PointerState{Visible: true, X: c.Position.X, Y: c.Position.Y}
	b := c.Shape.Bounds()
	// Yardparty falls back to the protocol default shape for pointers larger
	// than its advertised standard-pointer support. Position still works.
	if b.Dx() > maxRDPPointerSize || b.Dy() > maxRDPPointerSize {
		return state, nil
	}
	same := a.wireShape != nil && a.sourceHotspot == c.Hotspot && a.sourceShape.Bounds() == b
	if same {
		if c.Shape != a.sourceShape {
			// ShapeID is a source optimization, not a wire cache index.
			// Defend against missing or reused IDs by checking actual pixels.
			for y := 0; y < b.Dy(); y++ {
				p, q := c.Shape.Pix[y*c.Shape.Stride:y*c.Shape.Stride+b.Dx()*4], a.sourceShape.Pix[y*a.sourceShape.Stride:y*a.sourceShape.Stride+b.Dx()*4]
				if !bytes.Equal(p, q) {
					same = false
					break
				}
			}
		}
	}
	if !same {
		a.seq++
		p := &yard.PointerShape{ID: a.seq, Width: b.Dx(), Height: b.Dy(), HotX: c.Hotspot.X, HotY: c.Hotspot.Y, BGRA: make([]byte, b.Dx()*b.Dy()*4)}
		for y := 0; y < b.Dy(); y++ {
			src := c.Shape.Pix[y*c.Shape.Stride : y*c.Shape.Stride+b.Dx()*4]
			dst := p.BGRA[y*b.Dx()*4 : (y+1)*b.Dx()*4]
			for i := 0; i < len(dst); i += 4 {
				dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], src[i+3]
			}
		}
		a.wireShape = p
	}
	a.sourceShape, a.sourceHotspot = c.Shape, c.Hotspot
	state.Shape = a.wireShape
	return state, nil
}
