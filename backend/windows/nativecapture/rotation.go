package nativecapture

import (
	"fmt"
	"image"

	"github.com/VaalaCat/go-desktop/frame"
	cpustore "github.com/VaalaCat/go-desktop/internal/framestore"
)

// rotation matches DXGI_MODE_ROTATION values, and applies the clockwise
// compensation shown in Microsoft's Desktop Duplication sample. The raw
// acquired texture is always in the unrotated panel dimensions.
type rotation uint32

const (
	rotationUnspecified rotation = iota
	rotationIdentity
	rotation90
	rotation180
	rotation270
)

func (r rotation) valid() bool    { return r <= rotation270 }
func (r rotation) oriented() bool { return r == rotation90 || r == rotation180 || r == rotation270 }
func (r rotation) rawSize(visible image.Point) image.Point {
	if r == rotation90 || r == rotation270 {
		return image.Pt(visible.Y, visible.X)
	}
	return visible
}

// sourcePoint is the inverse mapping from display-oriented pixel coordinates
// to acquired texture coordinates. Every output pixel maps to one exact BGRA
// pixel; no interpolation and no implicit stride assumption.
func (r rotation) sourcePoint(p, raw image.Point) image.Point {
	switch r {
	case rotation90:
		return image.Pt(p.Y, raw.Y-1-p.X)
	case rotation180:
		return image.Pt(raw.X-1-p.X, raw.Y-1-p.Y)
	case rotation270:
		return image.Pt(raw.X-1-p.Y, p.X)
	default:
		return p
	}
}
func copyRotatedReadback(visible image.Point, r rotation, mapRead func() (mappedReadback, error)) ([]cpustore.Patch, error) {
	if !r.valid() || visible.X <= 0 || visible.Y <= 0 || visible.X > 65535 || visible.Y > 65535 || int64(visible.X)*int64(visible.Y) > frame.DefaultMaxPixels {
		return nil, fmt.Errorf("nativecapture: invalid rotated desktop dimensions")
	}
	if !r.oriented() {
		return copyReadback(visible, []image.Rectangle{{Max: visible}}, mapRead)
	}
	raw := r.rawSize(visible)
	b, e := frame.New(visible.X, visible.Y, 0)
	if e != nil {
		return nil, e
	}
	m, e := mapRead()
	if m.unmap != nil {
		defer m.unmap()
	}
	if e != nil {
		return nil, e
	}
	if m.unmap == nil || m.stride < raw.X*4 || m.stride > len(m.bytes)/raw.Y {
		return nil, fmt.Errorf("nativecapture: invalid rotated staging mapping")
	}
	// Tiled traversal for portrait output keeps both source and destination
	// working sets small, even though one axis must be read across rows.
	const tile = 32
	for y0 := 0; y0 < visible.Y; y0 += tile {
		for x0 := 0; x0 < visible.X; x0 += tile {
			for y := y0; y < min(y0+tile, visible.Y); y++ {
				for x := x0; x < min(x0+tile, visible.X); x++ {
					p := r.sourcePoint(image.Pt(x, y), raw)
					i, j := p.Y*m.stride+p.X*4, y*b.Stride+x*4
					copy(b.Pix[j:j+4], m.bytes[i:i+4])
				}
			}
		}
	}
	return []cpustore.Patch{{Rect: image.Rectangle{Max: visible}, Pix: b.Pix, Stride: b.Stride, Owned: true}}, nil
}
