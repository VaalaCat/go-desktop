package client

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"net"

	"github.com/VaalaCat/go-desktop/desktop"
	grdp "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
	"github.com/gen2brain/rdp/pdu"
)

// PointerSnapshot carries independent RDP cursor metadata. Default requests
// the viewer's local system arrow, not fabricated pixel data. PositionKnown
// is false until a server position update is actually received. Position is
// the last server-directed hotspot, not an acknowledgement of local input.
type PointerSnapshot struct {
	Sequence                        uint64
	ShapeID                         uint64
	Shape                           *image.NRGBA // immutable after publication; nil for Default
	Hotspot, Position               image.Point
	Visible, Default, PositionKnown bool
}

type pointerState struct {
	s       PointerSnapshot
	changed chan struct{}
	closed  bool
	err     error
}

func newPointerState() *pointerState { return &pointerState{changed: make(chan struct{})} }
func (p *pointerState) notify()      { p.s.Sequence++; close(p.changed); p.changed = make(chan struct{}) }
func (p *pointerState) close() {
	if !p.closed {
		p.closed = true
		close(p.changed)
	}
}
func (p *pointerState) shape(v *grdp.Pointer) {
	if p.closed || v == nil {
		return
	}
	old := p.s
	n := old
	switch {
	case v.Hidden:
		n.Visible = false
	case v.Default:
		n.Visible, n.Default, n.Shape, n.Hotspot = true, true, nil, image.Point{}
	default:
		if v.Width <= 0 || v.Height <= 0 || v.Width > desktop.MaxCursorDimension || v.Height > desktop.MaxCursorDimension || len(v.RGBA) != v.Width*v.Height*4 || v.HotX < 0 || v.HotY < 0 || v.HotX >= v.Width || v.HotY >= v.Height {
			p.err = errors.New("rdp: invalid pointer layout")
			p.notify()
			return
		}
		n.Visible, n.Default, n.Hotspot = true, false, image.Pt(v.HotX, v.HotY)
		if old.Shape == nil || old.Shape.Bounds() != image.Rect(0, 0, v.Width, v.Height) || old.Hotspot != n.Hotspot || !bytes.Equal(old.Shape.Pix, v.RGBA) {
			n.Shape = &image.NRGBA{Pix: bytes.Clone(v.RGBA), Stride: v.Width * 4, Rect: image.Rect(0, 0, v.Width, v.Height)}
		}
	}
	shapeChanged := n.Default != old.Default || n.Shape != old.Shape || n.Hotspot != old.Hotspot
	if shapeChanged {
		n.ShapeID++
	}
	if shapeChanged || n.Visible != old.Visible || old.Sequence == 0 || p.err != nil {
		p.s = n
		p.err = nil
		p.notify()
	}
}
func (p *pointerState) fastPath(code byte, data []byte) {
	if p.closed || code != pdu.FastPathUpdatePointerPos {
		return
	}
	if len(data) != 4 {
		p.err = errors.New("rdp: invalid pointer position")
		p.notify()
		return
	}
	pos := image.Pt(int(binary.LittleEndian.Uint16(data)), int(binary.LittleEndian.Uint16(data[2:])))
	if !p.s.PositionKnown || pos != p.s.Position {
		p.s.PositionKnown = true
		p.s.Position = pos
		p.notify()
	}
}

// CursorSnapshot observes the latest remote independent pointer and change
// channel, without drawing it into the frame or reading the local OS cursor.
// The application must keep pumping ReadFrame for wire updates; before an
// initial shape/position update the relevant state is unknown.
func (c *Client) CursorSnapshot() (PointerSnapshot, <-chan struct{}, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	p := c.pointer
	if p == nil {
		return PointerSnapshot{}, nil, desktop.ErrCursorUnavailable
	}
	if p.closed {
		return p.s, p.changed, net.ErrClosed
	}
	if p.err != nil {
		return p.s, p.changed, p.err
	}
	return p.s, p.changed, nil
}
