package rfb

import (
	"context"
	"fmt"
	"image"
	"io"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/hostwake"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// Standard RFB pseudo-encodings. RichCursor's alpha is one bit per pixel;
// clients that require full alpha can consume the native desktop.CursorSource
// API directly rather than lose precision on the RFB wire.
const (
	EncodingRichCursor int32 = -239
	EncodingPointerPos int32 = -232
	// EncodingVMwarePointerPos is VMware's alternate pointer position code.
	EncodingVMwarePointerPos int32 = 0x574d5666
)

type cursorWireState struct {
	rich, pointer      bool
	shapeSent, posSent bool
	lastShape, lastPos desktop.Cursor
}
type cursorDelta struct {
	cur        desktop.Cursor
	shape, pos bool
}

func (d cursorDelta) count() int {
	n := 0
	if d.shape {
		n++
	}
	if d.pos {
		n++
	}
	return n
}
func (d cursorDelta) fit(n int) cursorDelta {
	if n <= 0 {
		d.shape = false
		d.pos = false
	} else if n == 1 && d.shape {
		d.pos = false
	}
	return d
}
func (s *cursorWireState) reset() { s.shapeSent = false; s.posSent = false }
func (s *cursorWireState) plan(ctx context.Context, source desktop.Source, bounds image.Rectangle) (cursorDelta, <-chan struct{}) {
	if !s.rich && !s.pointer {
		return cursorDelta{}, nil
	}
	p, ok := source.(desktop.CursorSource)
	if !ok {
		return cursorDelta{}, nil
	}
	cur, ch, e := p.CursorSnapshot(ctx)
	if e != nil || cur.Validate() != nil {
		// A cursor backend can fail independently of capture. Hide the last
		// known cursor rather than disconnect a still usable screen.
		cur = desktop.Cursor{}
		if e != nil {
			ch = nil
		}
		if !s.shapeSent && !s.posSent {
			return cursorDelta{}, ch
		}
	}
	cur.Visible = cur.Visible && cur.Position.In(bounds)
	var d cursorDelta
	d.cur = cur
	d.shape = s.rich && (!s.shapeSent || cur.Visible != s.lastShape.Visible ||
		cur.Visible && (cur.ShapeID != s.lastShape.ShapeID || cur.Shape != s.lastShape.Shape || cur.Hotspot != s.lastShape.Hotspot))
	d.pos = s.pointer && cur.Visible && (!s.posSent || cur.Position != s.lastPos.Position || !s.lastShape.Visible && d.shape)
	return d, ch
}
func (s *cursorWireState) commit(d cursorDelta) {
	if d.shape {
		s.lastShape = d.cur
		s.shapeSent = true
		if !d.cur.Visible {
			s.posSent = false
		}
	}
	if d.pos {
		s.lastPos = d.cur
		s.posSent = true
	}
}

// Write pseudo-rectangles within the same FramebufferUpdate as image regions;
// no pixels or damage baseline changes are needed for pointer motion.
func (d cursorDelta) write(w io.Writer, p PixelFormat) error {
	if d.shape {
		c := d.cur
		r := image.Rectangle{}
		if c.Visible && c.Shape != nil {
			r = image.Rectangle{Min: c.Hotspot, Max: c.Hotspot.Add(c.Shape.Bounds().Size())}
		}
		h := rectHeader(r, EncodingRichCursor)
		if e := wire.Write(w, h[:]); e != nil {
			return e
		}
		if !r.Empty() {
			width, height := r.Dx(), r.Dy()
			row := make([]byte, width*4)
			encoded := make([]byte, width*p.bytes())
			maskStride := (width + 7) / 8
			mask := make([]byte, maskStride*height)
			for y := 0; y < height; y++ {
				for x := 0; x < width; x++ {
					i := y*c.Shape.Stride + x*4
					q := c.Shape.Pix[i : i+4]
					j := x * 4
					row[j], row[j+1], row[j+2], row[j+3] = q[2], q[1], q[0], 0
					if q[3] >= 128 {
						mask[y*maskStride+x/8] |= byte(1 << uint(7-x%8))
					}
				}
				p.encode(encoded, row)
				if e := wire.Write(w, encoded); e != nil {
					return e
				}
			}
			if e := wire.Write(w, mask); e != nil {
				return e
			}
		}
	}
	if d.pos {
		pt := d.cur.Position
		h := rectHeader(image.Rectangle{Min: pt, Max: pt}, EncodingPointerPos)
		return wire.Write(w, h[:])
	}
	return nil
}

// Cursor returns the latest independently decoded RFB cursor, if negotiated.
// The immutable shape remains valid across future framebuffer updates. A
// renderer can compose it at Position-Hotspot or use a local OS cursor.
func (c *Client) Cursor() (desktop.Cursor, bool) {
	c.cursorMu.RLock()
	defer c.cursorMu.RUnlock()
	return c.cursor, c.cursorReceived
}
func (c *Client) readCursor(enc int32, x, y, w, h int) error {
	if !c.cursorEnabled {
		return fmt.Errorf("rfb: cursor not negotiated")
	}
	if enc == EncodingPointerPos || enc == EncodingVMwarePointerPos {
		if enc == EncodingPointerPos && (w != 0 || h != 0) {
			return fmt.Errorf("rfb: invalid PointerPos")
		}
		c.cursorMu.Lock()
		c.cursor.Position = image.Pt(x, y)
		c.signalCursorChanged()
		c.cursorMu.Unlock()
		return nil
	}
	if w == 0 || h == 0 {
		c.cursorMu.Lock()
		c.cursor.Shape = nil
		c.cursor.Visible = false
		c.cursor.Hotspot = image.Point{}
		c.cursor.ShapeID++
		c.signalCursorChanged()
		c.cursorMu.Unlock()
		return nil
	}
	if w <= 0 || h <= 0 || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension || x < 0 || x >= w || y < 0 || y >= h {
		return fmt.Errorf("rfb: invalid RichCursor geometry")
	}
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	row := make([]byte, w*4)
	encoded := make([]byte, w*c.format.bytes())
	for yy := 0; yy < h; yy++ {
		if e := wire.Read(c.read, encoded); e != nil {
			return e
		}
		c.format.decode(row, encoded)
		for xx := 0; xx < w; xx++ {
			i := xx * 4
			j := yy*im.Stride + i
			im.Pix[j], im.Pix[j+1], im.Pix[j+2] = row[i+2], row[i+1], row[i]
		}
	}
	maskStride := (w + 7) / 8
	mask := make([]byte, maskStride)
	for yy := 0; yy < h; yy++ {
		if e := wire.Read(c.read, mask); e != nil {
			return e
		}
		for xx := 0; xx < w; xx++ {
			if mask[xx/8]&byte(1<<uint(7-xx%8)) != 0 {
				im.Pix[yy*im.Stride+xx*4+3] = 255
			}
		}
	}
	c.cursorMu.Lock()
	c.cursor.Shape = im
	c.cursor.Hotspot = image.Pt(x, y)
	c.cursor.Visible = true
	c.cursor.ShapeID++
	c.signalCursorChanged()
	c.cursorMu.Unlock()
	return nil
}

// signalCursorChanged wakes readers while cursorMu is held.
func (c *Client) signalCursorChanged() {
	c.cursorReceived = true
	hostwake.Signal(c.metadataWake)
	if c.cursorChanged != nil {
		close(c.cursorChanged)
		c.cursorChanged = make(chan struct{})
	}
}
