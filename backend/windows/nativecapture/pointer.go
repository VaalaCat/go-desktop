package nativecapture

import (
	"bytes"
	"context"
	"image"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
)

// Native DXGI shape info layout (24 bytes), positions are pointer top-left.
type pointerShapeInfo struct {
	Type, Width, Height, Pitch uint32
	HotX, HotY                 int32
}

func decodePointerShape(info pointerShapeInfo, data []byte) (*image.NRGBA, image.Point, error) {
	w, h, p := int(info.Width), int(info.Height), int(info.Pitch)
	mono := info.Type == 1
	if mono && h%2 != 0 {
		return nil, image.Point{}, desktop.ErrCursorUnavailable
	}
	if w < 1 || w > desktop.MaxCursorDimension || h < 1 || h > desktop.MaxCursorDimension*2 || p <= 0 || p > len(data)/h {
		return nil, image.Point{}, desktop.ErrCursorUnavailable
	}
	if mono {
		h /= 2
		if h < 1 || p < (w+7)/8 {
			return nil, image.Point{}, desktop.ErrCursorUnavailable
		}
	} else if h > desktop.MaxCursorDimension || p < w*4 || (info.Type != 2 && info.Type != 4) {
		return nil, image.Point{}, desktop.ErrCursorUnavailable
	}
	hot := image.Pt(int(info.HotX), int(info.HotY))
	dest := image.NewNRGBA(image.Rect(0, 0, w, h))
	if !hot.In(dest.Bounds()) {
		return nil, image.Point{}, desktop.ErrCursorUnavailable
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*dest.Stride + x*4
			if mono {
				bit := byte(0x80 >> uint(x%8))
				a, z := data[y*p+x/8]&bit != 0, data[(y+h)*p+x/8]&bit != 0
				if a && z {
					return nil, image.Point{}, desktop.ErrCursorUnavailable
				} // destination inversion
				if a {
					continue
				}
				if z {
					dest.Pix[i], dest.Pix[i+1], dest.Pix[i+2] = 255, 255, 255
				}
				dest.Pix[i+3] = 255
			} else {
				j := y*p + x*4
				b, g, r, a := data[j], data[j+1], data[j+2], data[j+3]
				if info.Type == 4 {
					// Masked-color zero replaces RGB; all-ones mask XORs the
					// destination (black XOR is transparent, other XOR not RGBA).
					if a == 255 {
						if r != 0 || g != 0 || b != 0 {
							return nil, image.Point{}, desktop.ErrCursorUnavailable
						}
						continue
					}
					if a != 0 {
						return nil, image.Point{}, desktop.ErrCursorUnavailable
					}
					a = 255
				}
				dest.Pix[i], dest.Pix[i+1], dest.Pix[i+2], dest.Pix[i+3] = r, g, b, a
			}
		}
	}
	return dest, hot, nil
}

type pointerStore struct {
	mu              sync.Mutex
	ch              chan struct{}
	value           desktop.Cursor
	top             image.Point
	visible, closed bool
}

func newPointerStore() *pointerStore { return &pointerStore{ch: make(chan struct{})} }
func (p *pointerStore) update(positionChanged bool, top image.Point, visible bool, shapeChanged bool, shape *image.NRGBA, hot image.Point) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	old := p.value
	if positionChanged {
		p.top = top
		p.visible = visible
	}
	if shapeChanged {
		if shape == nil {
			p.value.Shape = nil
			p.value.Hotspot = image.Point{}
		} else if old.Shape == nil || old.Hotspot != hot || old.Shape.Bounds() != shape.Bounds() || !bytes.Equal(old.Shape.Pix, shape.Pix) {
			p.value.Shape = shape
			p.value.Hotspot = hot
			p.value.ShapeID++
		}
	}
	p.value.Visible = p.visible && p.value.Shape != nil
	p.value.Position = p.top.Add(p.value.Hotspot)
	if p.value != old {
		close(p.ch)
		p.ch = make(chan struct{})
	}
}
func (p *pointerStore) snapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	if p == nil {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	return p.value, p.ch, nil
}
func (p *pointerStore) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.ch)
	}
}
